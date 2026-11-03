package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"
)

// AccountsDir is where accounts live inside the session directory, one directory each.
const AccountsDir = "accounts"

// An account is filed under the identifier of its Telegram user, which nobody can change:
// a username is changed by whoever holds the account, an identifier never. Until the
// account is signed in that identifier is not known, so a new account starts under a
// temporary name and moves once Telegram has said whose it is. A directory with any other
// name, such as one a person made by hand, moves the same way.
const pendingPrefix = "new-"

// namePattern is what an account directory may be called.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidAccountName checks the name of an account directory.
func ValidAccountName(name string) error {
	if !namePattern.MatchString(name) || name == "new" {
		return fmt.Errorf("%q cannot name an account directory: use up to 32 lowercase letters, digits "+
			"and dashes", name)
	}
	return nil
}

// AccountDir is the directory of one account inside the session directory.
func AccountDir(sessionDir, key string) string {
	return filepath.Join(sessionDir, AccountsDir, key)
}

// AccountsOptions configures the set of accounts.
type AccountsOptions struct {
	SessionDir string
	// APIID and APIHash are the application credentials, shared by every account.
	// Without them there are no accounts at all.
	APIID   int
	APIHash string
	Log     *slog.Logger
	// Renamed is told when an account moves from one key to another, so that what is
	// kept under the old key, its access rules, moves with it.
	Renamed func(from, to string) error
	// Described is given an account's dialogs whenever the account reads them.
	Described func([]Chat)
}

// Accounts holds every account this server runs, each with its own connection.
//
// They live in one process and share nothing but the application credentials. One
// account's connection dropping is that account's problem: it is marked as broken and
// retried, and the others carry on.
type Accounts struct {
	root      string
	enabled   bool
	log       *slog.Logger
	renamed   func(from, to string) error
	described func([]Chat)
	// build makes the client of one account; a field so the set can be tested without
	// Telegram.
	build func(key, dir string) (*UserClient, error)

	mu      sync.Mutex
	ctx     context.Context
	running map[string]*runningAccount
	// moves is waited on by tests: every move of an account runs on its own.
	moves sync.WaitGroup
}

type runningAccount struct {
	client *UserClient
	cancel context.CancelFunc
	done   chan struct{}
}

// NewAccounts builds the set. Nothing connects until Start.
func NewAccounts(opts AccountsOptions) *Accounts {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	return &Accounts{
		root:      filepath.Join(opts.SessionDir, AccountsDir),
		enabled:   opts.APIID != 0 && opts.APIHash != "",
		log:       log,
		renamed:   opts.Renamed,
		described: opts.Described,
		running:   map[string]*runningAccount{},
		build: func(key, dir string) (*UserClient, error) {
			return NewUser(UserOptions{Name: key, APIID: opts.APIID, APIHash: opts.APIHash, SessionDir: dir, Log: log})
		},
	}
}

// Enabled says whether accounts can be run at all: they need the application credentials.
func (a *Accounts) Enabled() bool { return a.enabled }

// Existing lists the account directories on disk, without starting anything.
func (a *Accounts) Existing() ([]string, error) {
	entries, err := os.ReadDir(a.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", a.root, err)
	}

	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := ValidAccountName(entry.Name()); err != nil {
			return nil, fmt.Errorf("%s: %w", a.root, err)
		}
		names = append(names, entry.Name())
	}
	return names, nil
}

// Start connects every account found on disk, and keeps the context for the ones added
// later. It returns at once: connections come up in the background.
func (a *Accounts) Start(ctx context.Context) error {
	names, err := a.Existing()
	if err != nil {
		return err
	}
	if len(names) > 0 && !a.enabled {
		return errors.New("accounts are configured on disk but TELEGRAM_API_ID and TELEGRAM_API_HASH are not set")
	}

	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()

	for _, name := range names {
		if _, err := a.launch(name); err != nil {
			return err
		}
	}
	return nil
}

func (a *Accounts) launch(key string) (*UserClient, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.ctx == nil {
		return nil, errors.New("the accounts have not been started")
	}
	if _, ok := a.running[key]; ok {
		return nil, fmt.Errorf("there is already an account %q", key)
	}

	client, err := a.build(key, filepath.Join(a.root, key))
	if err != nil {
		return nil, err
	}
	client.identified = func(user *tg.User) { a.identified(key, user) }
	client.described = a.described

	ctx, cancel := context.WithCancel(a.ctx)
	running := &runningAccount{client: client, cancel: cancel, done: make(chan struct{})}
	a.running[key] = running

	go func() {
		defer close(running.done)
		_ = client.Run(ctx)
	}()

	return client, nil
}

// identified files an account under its user once Telegram has named the user. It runs
// on the account's own connection, so the move itself runs apart from it: moving stops
// that connection.
func (a *Accounts) identified(key string, user *tg.User) {
	target := strconv.FormatInt(user.ID, 10)
	if key == target {
		return
	}

	a.moves.Add(1)
	go func() {
		defer a.moves.Done()
		a.move(key, target)
	}()
}

// move takes an account from one key to another: its connection is stopped, its directory
// renamed, its rules moved, and it is connected again under the new key. If the user
// already has an account here, the new authorisation is ended and dropped, and the account
// that was there stays as it was.
func (a *Accounts) move(from, to string) {
	a.mu.Lock()
	running, ok := a.running[from]
	_, taken := a.running[to]
	a.mu.Unlock()
	if !ok {
		return
	}

	if taken {
		ctx, cancel := context.WithTimeout(context.Background(), removeWait)
		err := running.client.LogOut(ctx)
		cancel()
		a.stop(from, running)
		_ = os.RemoveAll(filepath.Join(a.root, from))
		a.moveRules(from, to)
		a.log.Warn("account signed in twice; the second session was dropped", "account", to,
			"signed_out", err == nil)
		return
	}

	a.stop(from, running)

	if err := os.Rename(filepath.Join(a.root, from), filepath.Join(a.root, to)); err != nil {
		a.log.Warn("account could not be moved", "from", from, "to", to, "error", err.Error())
		if _, err := a.launch(from); err != nil {
			a.log.Warn("account could not be started again", "account", from, "error", err.Error())
		}
		return
	}

	a.moveRules(from, to)

	if _, err := a.launch(to); err != nil {
		a.log.Warn("account could not be started again", "account", to, "error", err.Error())
		return
	}
	a.log.Info("account filed under its user", "from", from, "to", to)
}

func (a *Accounts) moveRules(from, to string) {
	if a.renamed == nil {
		return
	}
	if err := a.renamed(from, to); err != nil {
		a.log.Warn("account rules not moved", "from", from, "to", to, "error", err.Error())
	}
}

// stop ends an account's connection and forgets it.
func (a *Accounts) stop(key string, running *runningAccount) {
	running.cancel()
	select {
	case <-running.done:
	case <-time.After(removeWait):
	}

	a.mu.Lock()
	if a.running[key] == running {
		delete(a.running, key)
	}
	a.mu.Unlock()
}

// Names lists the accounts by key, sorted.
func (a *Accounts) Names() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	names := make([]string, 0, len(a.running))
	for name := range a.running {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Get finds an account by key.
func (a *Accounts) Get(key string) (*UserClient, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	running, ok := a.running[key]
	if !ok {
		return nil, false
	}
	return running.client, true
}

// Find finds an account the way a caller names it: by user identifier, @username or the
// username without the @, in any case.
func (a *Accounts) Find(ref string) (string, *UserClient, bool) {
	bare := strings.TrimPrefix(strings.TrimSpace(ref), "@")
	if bare == "" {
		return "", nil, false
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if running, ok := a.running[bare]; ok {
		return bare, running.client, true
	}
	for key, running := range a.running {
		if username := running.client.Account().Username; username != "" && strings.EqualFold(username, bare) {
			return key, running.client, true
		}
	}
	return "", nil, false
}

// newKey makes the temporary name of an account that is not signed in yet.
func newKey() (string, error) {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("making an account name: %w", err)
	}
	return pendingPrefix + hex.EncodeToString(raw), nil
}

// Add creates a new account and connects it. It starts unauthorised, under a temporary
// key, and waits on the page for its owner to sign in; once signed in it moves under its
// user identifier.
func (a *Accounts) Add() (string, *UserClient, error) {
	if !a.enabled {
		return "", nil, errors.New("this server was started without TELEGRAM_API_ID and TELEGRAM_API_HASH, " +
			"so it cannot run accounts")
	}

	key, err := newKey()
	if err != nil {
		return "", nil, err
	}

	if err := os.MkdirAll(a.root, 0o700); err != nil {
		return "", nil, fmt.Errorf("creating %s: %w", a.root, err)
	}

	client, err := a.launch(key)
	if err != nil {
		return "", nil, err
	}

	a.log.Info("account added", "account", key)
	return key, client, nil
}

// removeWait bounds the wait for an account's connection to close on removal.
const removeWait = 30 * time.Second

// Remove signs an account out on Telegram's side, stops it and deletes its directory.
//
// An account that is signed in is signed out first, so that its authorisation does not
// outlive the file. If Telegram cannot be reached the account is removed anyway, as the
// owner asked, and the returned warning says the authorisation may still be listed among
// the account's active sessions.
func (a *Accounts) Remove(ctx context.Context, key string) (warning string, err error) {
	a.mu.Lock()
	running, ok := a.running[key]
	a.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("there is no account %q", key)
	}

	state := running.client.Account()
	switch {
	case state.SignedIn:
		if err := running.client.LogOut(ctx); err != nil {
			warning = "Telegram did not confirm the sign-out (" + err.Error() + "): " +
				"end this session from the account's active sessions in a Telegram app"
		}
	case !state.CanSignIn:
		// Not connected, so Telegram cannot be asked; whether the file held a working
		// authorisation is unknown.
		warning = "the account was not connected, so it could not be signed out: if it was signed in, " +
			"end this session from the account's active sessions in a Telegram app"
	}

	running.cancel()
	select {
	case <-running.done:
	case <-time.After(removeWait):
		return warning, fmt.Errorf("the connection of %q did not close in time", key)
	}

	a.mu.Lock()
	delete(a.running, key)
	a.mu.Unlock()

	if err := os.RemoveAll(filepath.Join(a.root, key)); err != nil {
		return warning, fmt.Errorf("deleting the session of %q: %w", key, err)
	}

	a.log.Info("account removed", "account", key)
	return warning, nil
}

// terminalLogin is Login, as a variable so the filing around it can be tested without
// Telegram.
var terminalLogin = Login

// LoginAccount signs a new account in from a terminal and files it under its user
// identifier, as the page does. An attempt that does not finish leaves nothing behind; an
// account that is already there is not replaced.
func LoginAccount(ctx context.Context, opts AccountsOptions, in io.Reader, out io.Writer) (string, error) {
	root := filepath.Join(opts.SessionDir, AccountsDir)
	key, err := newKey()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, key)

	user, err := terminalLogin(ctx, UserOptions{Name: key, APIID: opts.APIID, APIHash: opts.APIHash, SessionDir: dir}, in, out)
	if err != nil || user == nil {
		// An unauthorised session file is worth nothing.
		_ = os.RemoveAll(dir)
		if err == nil {
			err = errors.New("Telegram did not say who signed in")
		}
		return "", err
	}

	target := strconv.FormatInt(user.ID, 10)
	if _, err := os.Stat(filepath.Join(root, target)); err == nil {
		return "", fmt.Errorf("an account for user %d is already there; the new session was left in %s, "+
			"and the server will sign it out as a duplicate when it starts", user.ID, dir)
	}
	if err := os.Rename(dir, filepath.Join(root, target)); err != nil {
		return "", fmt.Errorf("filing the session under user %d: %w", user.ID, err)
	}

	fmt.Fprintf(out, "session saved to %s\n", filepath.Join(root, target, SessionFile))
	return target, nil
}
