package telegram

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
)

// fakeUsers says which Telegram user each account directory belongs to. A directory under
// a user identifier belongs to that user; any other is looked up here, and one that is not
// here is not signed in.
type fakeUsers struct {
	mu    sync.Mutex
	users map[string]int64
}

func (f *fakeUsers) of(key string) int64 {
	if id, err := strconv.ParseInt(key, 10, 64); err == nil {
		return id
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[key]
}

// testAccounts builds a set whose accounts connect to fakes that answer a sign-out.
func testAccounts(t *testing.T, sessionDir string, users map[string]int64) (*Accounts, *fakeUsers) {
	t.Helper()

	known := &fakeUsers{users: users}
	accounts := NewAccounts(AccountsOptions{SessionDir: sessionDir, APIID: 1, APIHash: "hash"})
	accounts.build = func(key, dir string) (*UserClient, error) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		client := newUserClient(key, dir, nil)
		client.refresh = func(context.Context) error { return nil }
		client.status = func(context.Context) (*auth.Status, error) {
			id := known.of(key)
			if id == 0 {
				return &auth.Status{Authorized: false}, nil
			}
			return &auth.Status{Authorized: true, User: &tg.User{ID: id, FirstName: "user", Username: "user" + strconv.FormatInt(id, 10)}}, nil
		}
		api := tg.NewClient(&fakeInvoker{t: t})
		client.dial = func() connection { return holding(api) }
		return client, nil
	}
	t.Cleanup(accounts.moves.Wait)
	return accounts, known
}

func started(t *testing.T, accounts *Accounts) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := accounts.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
}

// waitAccount waits until an account is there under a key and in a state.
func waitAccount(t *testing.T, accounts *Accounts, key string, state ConnState) *UserClient {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if client, ok := accounts.Get(key); ok && client.Account().State == state {
			return client
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("account %s did not reach %s; accounts are %v", key, state, accounts.Names())
	return nil
}

func TestValidAccountName(t *testing.T) {
	for _, name := range []string{"global", "100200300", "new-0a1b2c3d", "a"} {
		if err := ValidAccountName(name); err != nil {
			t.Errorf("%q was refused: %v", name, err)
		}
	}
	for _, name := range []string{"", "new", "Global", "-x", "a_b", "a/b", "..", strings.Repeat("a", 33)} {
		if err := ValidAccountName(name); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}

func TestAccountsStartWhatIsOnDisk(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"101", "202"} {
		if err := os.MkdirAll(AccountDir(dir, key), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A stray file next to the accounts is not an account.
	if err := os.WriteFile(filepath.Join(dir, AccountsDir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	accounts, _ := testAccounts(t, dir, nil)
	started(t, accounts)

	if names := accounts.Names(); len(names) != 2 || names[0] != "101" || names[1] != "202" {
		t.Errorf("Names = %v", names)
	}
	waitAccount(t, accounts, "202", StateReady)

	if _, ok := accounts.Get("nobody"); ok {
		t.Error("an account that does not exist was found")
	}
}

// A caller names an account by its user identifier, @username or username; nothing else
// finds it.
func TestFindAnAccount(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(AccountDir(dir, "101"), 0o700); err != nil {
		t.Fatal(err)
	}
	accounts, _ := testAccounts(t, dir, nil)
	started(t, accounts)
	waitAccount(t, accounts, "101", StateReady)

	for _, ref := range []string{"101", "@user101", "user101", " @USER101 "} {
		if key, _, ok := accounts.Find(ref); !ok || key != "101" {
			t.Errorf("%q found (%q, %v)", ref, key, ok)
		}
	}
	for _, ref := range []string{"", "@", "102", "@someone"} {
		if _, _, ok := accounts.Find(ref); ok {
			t.Errorf("%q found an account", ref)
		}
	}
}

// An account under a name of its own, such as one carried over from v0 or a new one under
// its temporary name, moves under its user identifier once Telegram names the user, and
// its rules move with it.
func TestAnAccountMovesUnderItsUser(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(AccountDir(dir, "global"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(AccountDir(dir, "global"), SessionFile), []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}

	accounts, _ := testAccounts(t, dir, map[string]int64{"global": 100200300})
	var renamed []string
	var mu sync.Mutex
	accounts.renamed = func(from, to string) error {
		mu.Lock()
		renamed = append(renamed, from+">"+to)
		mu.Unlock()
		return nil
	}
	started(t, accounts)

	waitAccount(t, accounts, "100200300", StateReady)
	accounts.moves.Wait()

	if _, ok := accounts.Get("global"); ok {
		t.Error("the account is still under its old name")
	}
	if _, err := os.Stat(filepath.Join(AccountDir(dir, "100200300"), SessionFile)); err != nil {
		t.Errorf("the session did not move: %v", err)
	}
	if _, err := os.Stat(AccountDir(dir, "global")); !os.IsNotExist(err) {
		t.Errorf("the old directory is still there: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(renamed) != 1 || renamed[0] != "global>100200300" {
		t.Errorf("the rules were moved %v", renamed)
	}
}

// A new account waits under a temporary name for its owner, and once signed in on the page
// is filed under its user.
func TestAddAccount(t *testing.T) {
	dir := t.TempDir()
	accounts, users := testAccounts(t, dir, map[string]int64{})

	if _, _, err := accounts.Add(); err == nil {
		t.Error("an account was added before the set was started")
	}
	started(t, accounts)

	key, client, err := accounts.Add()
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !strings.HasPrefix(key, pendingPrefix) {
		t.Errorf("a new account is filed under %q", key)
	}
	waitState(t, client, StateSignIn)

	users.mu.Lock()
	users.users[key] = 555
	users.mu.Unlock()
	client.markSignedIn(&tg.User{ID: 555, Username: "fresh"})

	waitAccount(t, accounts, "555", StateReady)
	accounts.moves.Wait()
	if _, ok := accounts.Get(key); ok {
		t.Error("the account kept its temporary name")
	}

	disabled := NewAccounts(AccountsOptions{SessionDir: t.TempDir()})
	if _, _, err := disabled.Add(); err == nil {
		t.Error("an account was added without credentials")
	}
}

// The same person signed in twice: the second session is signed out and dropped, and the
// account that was there stays.
func TestTheSameUserTwice(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"555", "global"} {
		if err := os.MkdirAll(AccountDir(dir, key), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	accounts, _ := testAccounts(t, dir, map[string]int64{"global": 555})
	started(t, accounts)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := accounts.Get("global"); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	accounts.moves.Wait()

	if names := accounts.Names(); len(names) != 1 || names[0] != "555" {
		t.Errorf("Names = %v", names)
	}
	if _, err := os.Stat(AccountDir(dir, "global")); !os.IsNotExist(err) {
		t.Errorf("the duplicate session is still on disk: %v", err)
	}
}

// A directory that cannot be renamed keeps the account where it was.
func TestAMoveThatFails(t *testing.T) {
	accounts, _ := testAccounts(t, t.TempDir(), nil)
	started(t, accounts)

	key, _, err := accounts.Add()
	if err != nil {
		t.Fatal(err)
	}
	// The target is a file, so the directory cannot take its name.
	if err := os.WriteFile(filepath.Join(accounts.root, "777"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(accounts.root, "777", "x"), 0o700); err == nil {
		t.Fatal("the blocking file is a directory")
	}

	accounts.move(key, "777")
	if _, ok := accounts.Get(key); !ok {
		t.Error("an account that could not move was lost")
	}

	// Moving an account that is not there is nothing.
	accounts.move("new-nothing", "1")
}

func TestAccountsStartRefusals(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(AccountDir(dir, "Bad_Name"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := func() error { a, _ := testAccounts(t, dir, nil); return a.Start(context.Background()) }(); err == nil {
		t.Error("a directory with an invalid name was taken for an account")
	}

	dir = t.TempDir()
	if err := os.MkdirAll(AccountDir(dir, "101"), 0o700); err != nil {
		t.Fatal(err)
	}
	disabled := NewAccounts(AccountsOptions{SessionDir: dir})
	if disabled.Enabled() {
		t.Error("accounts are enabled without credentials")
	}
	if err := disabled.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "TELEGRAM_API_ID") {
		t.Errorf("accounts on disk without credentials: %v", err)
	}

	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, AccountsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := func() error { a, _ := testAccounts(t, dir, nil); return a.Start(context.Background()) }(); err == nil {
		t.Error("an unreadable accounts directory was taken for an empty one")
	}
}

func TestAddAccountWhenTheClientCannotBeBuilt(t *testing.T) {
	accounts, _ := testAccounts(t, t.TempDir(), nil)
	accounts.build = func(string, string) (*UserClient, error) { return nil, errDown }
	started(t, accounts)

	if _, _, err := accounts.Add(); !errors.Is(err, errDown) {
		t.Errorf("Add = %v", err)
	}
}

// Removing a signed in account signs it out first, so the authorisation does not outlive
// the file, then deletes the file.
func TestRemoveAccount(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(AccountDir(dir, "101"), 0o700); err != nil {
		t.Fatal(err)
	}

	accounts, _ := testAccounts(t, dir, nil)
	started(t, accounts)
	waitAccount(t, accounts, "101", StateReady)

	warning, err := accounts.Remove(context.Background(), "101")
	if err != nil || warning != "" {
		t.Fatalf("Remove = (%q, %v)", warning, err)
	}
	if _, ok := accounts.Get("101"); ok {
		t.Error("the account is still there")
	}
	if _, err := os.Stat(AccountDir(dir, "101")); !os.IsNotExist(err) {
		t.Errorf("the session is still on disk: %v", err)
	}
	if _, err := accounts.Remove(context.Background(), "101"); err == nil {
		t.Error("an account was removed twice")
	}
}

// An account Telegram cannot be asked about is removed anyway, with a warning that says
// what is left to do by hand.
func TestRemoveAccountWhoseSignOutFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(AccountDir(dir, "101"), 0o700); err != nil {
		t.Fatal(err)
	}
	accounts, _ := testAccounts(t, dir, nil)
	build := accounts.build
	accounts.build = func(key, dir string) (*UserClient, error) {
		client, err := build(key, dir)
		if err != nil {
			return nil, err
		}
		api := tg.NewClient(&fakeInvoker{t: t, fail: errDown})
		client.dial = func() connection { return holding(api) }
		return client, nil
	}
	started(t, accounts)
	waitAccount(t, accounts, "101", StateReady)

	warning, err := accounts.Remove(context.Background(), "101")
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if !strings.Contains(warning, "active sessions") {
		t.Errorf("the warning is %q", warning)
	}
}

// An account whose connection is down cannot be signed out, and the owner is told so.
func TestRemoveAnAccountThatIsNotConnected(t *testing.T) {
	accounts, _ := testAccounts(t, t.TempDir(), nil)
	accounts.build = func(key, dir string) (*UserClient, error) {
		client := newUserClient(key, dir, nil)
		client.after = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
		client.dial = func() connection {
			return &fakeConn{run: func(context.Context, func(context.Context) error) error { return errDown }}
		}
		return client, nil
	}
	started(t, accounts)

	key, client, err := accounts.Add()
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, client, StateBroken)

	warning, err := accounts.Remove(context.Background(), key)
	if err != nil || !strings.Contains(warning, "not connected") {
		t.Errorf("Remove = (%q, %v)", warning, err)
	}
}

func TestRemoveAnAccountThatNeverSignedIn(t *testing.T) {
	accounts, _ := testAccounts(t, t.TempDir(), map[string]int64{})
	started(t, accounts)

	key, client, err := accounts.Add()
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, client, StateSignIn)

	if warning, err := accounts.Remove(context.Background(), key); err != nil || warning != "" {
		t.Errorf("Remove = (%q, %v)", warning, err)
	}
}

// The login command files the session under the user it signed in, and leaves nothing
// behind when the sign-in does not finish.
func TestLoginAccount(t *testing.T) {
	defer func(original func(context.Context, UserOptions, io.Reader, io.Writer) (*tg.User, error)) {
		terminalLogin = original
	}(terminalLogin)

	dir := t.TempDir()
	terminalLogin = func(_ context.Context, opts UserOptions, _ io.Reader, _ io.Writer) (*tg.User, error) {
		if err := os.MkdirAll(opts.SessionDir, 0o700); err != nil {
			return nil, err
		}
		return &tg.User{ID: 4242}, os.WriteFile(filepath.Join(opts.SessionDir, SessionFile), []byte("s"), 0o600)
	}

	var out strings.Builder
	key, err := LoginAccount(context.Background(), AccountsOptions{SessionDir: dir}, strings.NewReader(""), &out)
	if err != nil || key != "4242" {
		t.Fatalf("LoginAccount = (%q, %v)", key, err)
	}
	if _, err := os.Stat(filepath.Join(AccountDir(dir, "4242"), SessionFile)); err != nil {
		t.Errorf("the session is not filed under the user: %v", err)
	}

	// The same user again is not filed over the account that is there.
	if _, err := LoginAccount(context.Background(), AccountsOptions{SessionDir: dir}, strings.NewReader(""), &out); err == nil ||
		!strings.Contains(err.Error(), "already there") {
		t.Errorf("a second login of the same user: %v", err)
	}

	terminalLogin = func(_ context.Context, opts UserOptions, _ io.Reader, _ io.Writer) (*tg.User, error) {
		_ = os.MkdirAll(opts.SessionDir, 0o700)
		return nil, errDown
	}
	before, _ := os.ReadDir(filepath.Join(dir, AccountsDir))
	if _, err := LoginAccount(context.Background(), AccountsOptions{SessionDir: dir}, strings.NewReader(""), &out); !errors.Is(err, errDown) {
		t.Errorf("a failed login: %v", err)
	}
	after, _ := os.ReadDir(filepath.Join(dir, AccountsDir))
	if len(after) != len(before) {
		t.Error("a failed login left a directory behind")
	}

	terminalLogin = func(context.Context, UserOptions, io.Reader, io.Writer) (*tg.User, error) { return nil, nil }
	if _, err := LoginAccount(context.Background(), AccountsOptions{SessionDir: dir}, strings.NewReader(""), &out); err == nil {
		t.Error("a login that named nobody was taken for a success")
	}
}

func TestAccountHandle(t *testing.T) {
	if got := (Account{Username: "anna", ID: 5}).Handle("5"); got != "@anna" {
		t.Errorf("with a username: %q", got)
	}
	if got := (Account{ID: 5}).Handle("5"); got != "5" {
		t.Errorf("without a username: %q", got)
	}
	if got := (Account{}).Handle("new-1"); got != "new-1" {
		t.Errorf("before sign-in: %q", got)
	}
}
