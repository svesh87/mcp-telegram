package telegram

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

// fakeConn stands in for gotd's client: run decides what one connection does.
type fakeConn struct {
	api *tg.Client
	run func(ctx context.Context, f func(context.Context) error) error
}

func (c *fakeConn) Run(ctx context.Context, f func(context.Context) error) error {
	return c.run(ctx, f)
}
func (c *fakeConn) API() *tg.Client    { return c.api }
func (c *fakeConn) Auth() *auth.Client { return auth.NewClient(c.api, rand.Reader, 1, "hash") }
func (c *fakeConn) Download(location tg.InputFileLocationClass) *downloader.Builder {
	return downloader.NewDownloader().Download(c.api, location)
}

// holding is a connection that comes up and stays up until it is told to stop.
func holding(api *tg.Client) *fakeConn {
	return &fakeConn{api: api, run: func(ctx context.Context, f func(context.Context) error) error { return f(ctx) }}
}

func statusOf(status *auth.Status, err error) func(context.Context) (*auth.Status, error) {
	return func(context.Context) (*auth.Status, error) { return status, err }
}

// runStart runs start in the background and returns where its result lands.
func runStart(client *UserClient, status *auth.Status) (context.CancelFunc, chan error) {
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- client.start(ctx, statusOf(status, nil)) }()
	return cancel, result
}

// waitState waits until the client reaches a state.
func waitState(t *testing.T, client *UserClient, want ConnState) {
	t.Helper()

	deadline := time.After(5 * time.Second)
	for {
		client.mu.Lock()
		state, changed := client.state, client.changed
		client.mu.Unlock()

		if state == want {
			return
		}

		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("timed out waiting for %s, the client is %s", want, state)
		}
	}
}

func TestStartOnAnAuthorisedSession(t *testing.T) {
	client := testClient()
	cancel, result := runStart(client, &auth.Status{Authorized: true, User: &tg.User{ID: 42, FirstName: "Ann"}})

	waitState(t, client, StateReady)
	if client.selfID != 42 {
		t.Errorf("selfID = %d, want 42", client.selfID)
	}
	if account := client.Account(); !account.SignedIn || account.Name != "Ann" || account.State != StateReady {
		t.Errorf("Account = %+v", account)
	}

	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Errorf("start ended with %v", err)
	}
}

func TestStartFailures(t *testing.T) {
	client := testClient()
	if err := client.start(context.Background(), statusOf(nil, errors.New("no network"))); err == nil {
		t.Error("a failed status check was ignored")
	}

	client = testClient()
	client.refresh = func(context.Context) error { return errors.New("no dialogs") }
	if err := client.start(context.Background(), statusOf(&auth.Status{Authorized: true}, nil)); err == nil {
		t.Error("a failed dialog list was ignored")
	}
}

// An unauthorised session keeps its connection, says so to tools at once, and carries on
// as soon as the page signs it in: no restart.
func TestStartWaitsForTheWebLogin(t *testing.T) {
	client := testClient()

	if account := client.Account(); account.CanSignIn || account.Problem == "" {
		t.Errorf("before connecting, Account = %+v", account)
	}
	if _, err := client.authForLogin(); err == nil {
		t.Error("a sign-in was offered before the connection was up")
	}

	cancel, result := runStart(client, &auth.Status{Authorized: false})
	defer cancel()

	waitState(t, client, StateSignIn)

	if err := client.Wait(context.Background()); !errors.Is(err, ErrLoginPending) {
		t.Errorf("Wait while waiting for a person = %v, want ErrLoginPending", err)
	}
	if account := client.Account(); !account.CanSignIn || account.SignedIn {
		t.Errorf("while waiting, Account = %+v", account)
	}

	client.mu.Lock()
	client.conn = holding(nil)
	client.mu.Unlock()
	if _, err := client.authForLogin(); err != nil {
		t.Errorf("no sign-in was offered on a waiting session: %v", err)
	}

	client.markSignedIn(&tg.User{ID: 5, FirstName: "Bob", Username: "bob"})
	client.markSignedIn(&tg.User{ID: 5}) // a second report changes nothing and does not block

	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	waitState(t, client, StateReady)
	if err := client.Wait(ctx); err != nil {
		t.Fatalf("Wait after the sign-in: %v", err)
	}
	if client.selfID != 5 {
		t.Errorf("selfID = %d, want 5", client.selfID)
	}
	if account := client.Account(); !account.SignedIn || account.Username != "bob" {
		t.Errorf("after the sign-in, Account = %+v", account)
	}
	if _, err := client.authForLogin(); err == nil {
		t.Error("a second sign-in was offered on a signed in session")
	}

	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Errorf("start ended with %v", err)
	}
}

func TestStartWaitingForTheWebLoginStopsWithTheContext(t *testing.T) {
	client := testClient()
	cancel, result := runStart(client, &auth.Status{Authorized: false})

	waitState(t, client, StateSignIn)
	cancel()

	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Errorf("start ended with %v", err)
	}
}

func TestAccountInEveryState(t *testing.T) {
	client := broken(testClient())
	client.setSelf(&tg.User{ID: 1, FirstName: "Ann", Username: "ann"})

	account := client.Account()
	if account.SignedIn || account.CanSignIn || !strings.Contains(account.Problem, errDown.Error()) {
		t.Errorf("a broken account = %+v", account)
	}
	// Who it was is still shown, so the page can say whose connection is down.
	if account.Name != "Ann" || account.Username != "ann" {
		t.Errorf("a broken account lost its name: %+v", account)
	}
	if _, err := client.authForLogin(); err == nil {
		t.Error("a sign-in was offered on a broken connection")
	}

	client.setState(StateStopped, context.Canceled, time.Time{})
	if account := client.Account(); account.Problem == "" {
		t.Errorf("a stopped account = %+v", account)
	}

	client.setState(StateLoading, nil, time.Time{})
	if account := client.Account(); !account.SignedIn {
		t.Errorf("a loading account = %+v", account)
	}
}

func TestWebLoginIsOnePerAccount(t *testing.T) {
	client := testClient()
	if client.WebLogin() != client.WebLogin() {
		t.Error("each request got its own sign-in, so an attempt in progress would be lost")
	}
}

func TestWebLoginFromAWaitingClient(t *testing.T) {
	client := testClient()
	cancel, _ := runStart(client, &auth.Status{Authorized: false})
	defer cancel()
	waitState(t, client, StateSignIn)

	login := client.WebLogin()
	if !login.Account().CanSignIn {
		t.Errorf("Account = %+v", login.Account())
	}

	login.client = func() (authClient, error) { return &fakeAuth{code: "1", user: &tg.User{ID: 3}}, nil }
	step, err := login.Start(context.Background(), testPhone)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := login.Code(context.Background(), step.Flow, "1"); err != nil {
		t.Fatalf("Code: %v", err)
	}

	waitState(t, client, StateReady)
}

// fakeClock lets the reconnection run without waiting, and records the pauses it asked for.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	delays []time.Duration
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(delay time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.delays = append(c.delays, delay)
	c.mu.Unlock()

	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

func (c *fakeClock) Delays() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.delays...)
}

// A connection that keeps failing is retried with a growing pause, up to a ceiling, and
// the account is reported as broken in between; once one holds, it is ready again.
func TestRunReconnectsWithBackoff(t *testing.T) {
	client := testClient()
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	client.now, client.after = clock.Now, clock.After
	client.status = statusOf(&auth.Status{Authorized: true, User: &tg.User{ID: 1}}, nil)

	failures := 9
	dials := 0
	client.dial = func() connection {
		dials++
		if dials <= failures {
			return &fakeConn{run: func(context.Context, func(context.Context) error) error { return errDown }}
		}
		return holding(nil)
	}

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- client.Run(ctx) }()

	waitState(t, client, StateReady)

	delays := clock.Delays()
	if len(delays) != failures {
		t.Fatalf("%d pauses for %d failures", len(delays), failures)
	}
	if delays[0] != retryFirst || delays[1] != 2*retryFirst {
		t.Errorf("the pauses start %v, want %v doubling", delays[:2], retryFirst)
	}
	if delays[len(delays)-1] != retryMax {
		t.Errorf("the pause did not stop growing at %v: %v", retryMax, delays)
	}

	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Errorf("Run ended with %v", err)
	}
	if client.Account().State != StateStopped {
		t.Errorf("after Run the account is %s", client.Account().State)
	}
}

// A connection that held for a while and then dropped starts the pauses over: it blinked,
// and should be back in seconds.
func TestRunStartsThePauseOverAfterAStableConnection(t *testing.T) {
	client := testClient()
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	client.now, client.after = clock.Now, clock.After

	dials := 0
	done := make(chan struct{})
	client.dial = func() connection {
		dials++
		switch dials {
		case 1, 2:
			return &fakeConn{run: func(context.Context, func(context.Context) error) error { return errDown }}
		case 3:
			return &fakeConn{run: func(context.Context, func(context.Context) error) error {
				clock.mu.Lock()
				clock.now = clock.now.Add(2 * retryStable)
				clock.mu.Unlock()
				return nil
			}}
		default:
			close(done)
			return &fakeConn{run: func(ctx context.Context, _ func(context.Context) error) error {
				<-ctx.Done()
				return ctx.Err()
			}}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- client.Run(ctx) }()

	<-done
	cancel()
	<-result

	delays := clock.Delays()
	want := []time.Duration{retryFirst, 2 * retryFirst, retryFirst}
	if len(delays) != len(want) {
		t.Fatalf("pauses %v, want %v", delays, want)
	}
	for i := range want {
		if delays[i] != want[i] {
			t.Errorf("pauses %v, want %v", delays, want)
		}
	}
}

// A context that ends while the account waits for its next attempt stops it at once.
func TestRunStopsWhileWaitingToRetry(t *testing.T) {
	client := testClient()
	ctx, cancel := context.WithCancel(context.Background())

	client.after = func(time.Duration) <-chan time.Time {
		cancel()
		return make(chan time.Time)
	}
	client.dial = func() connection {
		return &fakeConn{run: func(context.Context, func(context.Context) error) error { return nil }}
	}

	if err := client.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Run ended with %v", err)
	}
}

// AUTH_RESTART on the page drops the connection, sets the session file aside and connects
// again with a fresh one, which is what the login command would do by hand.
func TestRestartSignInSetsTheSessionAside(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, SessionFile), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	client := newUserClient("test", dir, nil)
	client.refresh = func(context.Context) error { return nil }
	client.status = statusOf(&auth.Status{Authorized: false}, nil)

	dials := 0
	var mu sync.Mutex
	client.dial = func() connection {
		mu.Lock()
		dials++
		mu.Unlock()
		return holding(nil)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = client.Run(ctx) }()

	waitState(t, client, StateSignIn)

	// The stale attempt is on the page; it answers AUTH_RESTART by restarting.
	client.WebLogin().restart()

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := dials
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the account did not connect again")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitState(t, client, StateSignIn)

	if _, err := os.Stat(filepath.Join(dir, SessionFile)); !os.IsNotExist(err) {
		t.Errorf("the stale session file is still in place: %v", err)
	}
	moved, _ := filepath.Glob(filepath.Join(dir, SessionFile+".replaced-*"))
	if len(moved) != 1 {
		t.Errorf("the stale session file was not kept aside: %v", moved)
	}
}

func TestLogOutOfASignedInAccount(t *testing.T) {
	invoker := &fakeInvoker{t: t}
	client := wired(t, invoker)

	if err := client.LogOut(context.Background()); err != nil {
		t.Fatalf("LogOut: %v", err)
	}
	if len(invoker.calls) != 1 || invoker.calls[0] != "logOut" {
		t.Errorf("Telegram was asked %v", invoker.calls)
	}

	invoker.fail = errDown
	if err := client.LogOut(context.Background()); !errors.Is(err, errDown) {
		t.Errorf("a failed sign-out answered %v", err)
	}
}

func TestNewUserBuildsARealConnection(t *testing.T) {
	client, err := NewUser(UserOptions{Name: "global", APIID: 1, APIHash: "hash", SessionDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if client.Name() != "global" {
		t.Errorf("the account is called %q", client.Name())
	}
	if conn := client.dial(); conn == nil || conn.API() == nil {
		t.Error("no connection was built")
	}
}
