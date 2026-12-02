package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/telegram/query/messages"
	"github.com/gotd/td/tg"
)

// SessionFile is the name of the MTProto session inside an account's directory. One file,
// one connection: it holds the connection keys, and two clients sharing it fight over the
// same authorisation.
const SessionFile = "user.session"

// Page sizes. Telegram caps a single request well below the size of a real history, so
// every read here paginates.
const (
	historyBatch = 100
	dialogBatch  = 100
	searchLimit  = 100
)

// Reconnection. A dropped connection is retried after a pause that doubles each time, up
// to a ceiling, and starts small again once a connection has held for a while: an account
// that is down for an hour should not be hammered, and one that blinked should be back in
// seconds.
const (
	retryFirst  = 5 * time.Second
	retryMax    = 5 * time.Minute
	retryStable = time.Minute
)

// connectWait bounds how long a tool call waits for a connection that is still coming up.
// A call cannot wait for ever, and an answer that says "connecting" is more use than a
// call that hangs.
const connectWait = 30 * time.Second

// ErrLoginPending says the account is connected and waiting for its owner to sign it in on
// the server's page. A tool call cannot wait for a person, so it gets this at once.
var ErrLoginPending = errors.New(
	"this account is not signed in: the owner has to sign it in on the server's page")

// ConnState says where an account's connection stands.
type ConnState string

// States of an account's connection.
const (
	StateConnecting ConnState = "connecting"
	StateSignIn     ConnState = "sign-in"
	StateLoading    ConnState = "loading"
	StateReady      ConnState = "ready"
	StateBroken     ConnState = "broken"
	StateStopped    ConnState = "stopped"
)

// connection is the part of gotd's client this one uses. A client cannot be run twice, so
// every reconnection builds a new one; the interface is what lets the reconnection be
// tested without Telegram.
type connection interface {
	Run(ctx context.Context, f func(ctx context.Context) error) error
	API() *tg.Client
	Auth() *auth.Client
	Download(location tg.InputFileLocationClass) *downloader.Builder
}

// UserOptions configures one account.
type UserOptions struct {
	// Name is the account's short name on this server.
	Name       string
	APIID      int
	APIHash    string
	SessionDir string
	Log        *slog.Logger
}

// UserClient reaches Telegram as the account behind one session file.
//
// The connection is held for as long as the server runs, and every caller shares it. When
// it drops, the account is marked as broken, its tools say so, and it is connected again
// after a pause; the rest of the server, other accounts included, carries on.
type UserClient struct {
	name  string
	dir   string
	dial  func() connection
	log   *slog.Logger
	now   func() time.Time
	after func(time.Duration) <-chan time.Time

	cache *peerCache

	// refresh reloads the dialog list, and status asks whether the session is signed in.
	// Both are fields so that the policy around them can be tested without a connection.
	refresh func(ctx context.Context) error
	status  func(ctx context.Context) (*auth.Status, error)

	// signal carries a sign-in from the page to the connection waiting for it.
	signal chan *tg.User

	// identified is told who the session belongs to as soon as that is known, which is how
	// the set of accounts files an account under its Telegram user identifier. Nil means
	// nobody asked.
	identified func(*tg.User)

	// described is given the dialogs every time the list is read, so that what is kept
	// about them elsewhere, the titles and kinds shown with the access rules, stays current.
	described func([]Chat)

	// fetchFile stands in for downloading a file into memory in tests.
	fetchFile func(ctx context.Context, location tg.InputFileLocationClass, limit int) ([]byte, bool, error)

	mu   sync.Mutex
	conn connection
	// topicTitles remembers the titles of forum topics already asked about.
	topicTitles map[topicKey]string
	raw         *tg.Client
	state       ConnState
	err         error
	retry       time.Time
	// changed is closed and replaced on every change of state, which is how waiters
	// wake up.
	changed chan struct{}
	// reset asks the next reconnection to set the session file aside first.
	reset  bool
	cancel context.CancelFunc

	// self is the signed in account, for the page to name.
	self *tg.User
	// selfID is the account's own identifier. Whether a message is outgoing is decided by
	// who wrote it rather than by the per-message flag: Telegram does not always set that
	// flag on history read by another session, and a message from oneself is a message from
	// oneself either way.
	selfID int64
	// dialogs is the dialog list in Telegram's order, most recent first, for the page.
	dialogs []int64
	// web is the account's sign-in, made on first use.
	web *WebLogin
}

// NewUser builds the client. It does not connect: Run does.
func NewUser(opts UserOptions) (*UserClient, error) {
	if opts.SessionDir == "" {
		return nil, errors.New("a session directory is required for an account")
	}

	// 0700, because the file inside is an authorisation for the account.
	if err := os.MkdirAll(opts.SessionDir, 0o700); err != nil {
		return nil, fmt.Errorf("session directory %s: %w", opts.SessionDir, err)
	}

	user := newUserClient(opts.Name, opts.SessionDir, opts.Log)
	// One pacer per account, kept across reconnections: Telegram's patience is per account,
	// not per connection.
	pace := newPacer(opts.Name, user.log)
	user.dial = func() connection {
		return telegram.NewClient(opts.APIID, opts.APIHash, telegram.Options{
			SessionStorage: &session.FileStorage{Path: filepath.Join(opts.SessionDir, SessionFile)},
			// This server answers questions and sends what it is told to send. It does not
			// watch chats, so the update stream is dead weight.
			NoUpdates:   true,
			Middlewares: []telegram.Middleware{pace},
		})
	}

	return user, nil
}

func newUserClient(name, dir string, log *slog.Logger) *UserClient {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	user := &UserClient{
		name:    name,
		dir:     dir,
		log:     log,
		now:     time.Now,
		after:   time.After,
		cache:   newPeerCache(),
		signal:  make(chan *tg.User, 1),
		state:   StateConnecting,
		changed: make(chan struct{}),
	}
	user.refresh = user.loadDialogs

	return user
}

// Name is the account's short name on this server.
func (u *UserClient) Name() string { return u.name }

// Run holds the connection until ctx ends, connecting again whenever it drops. It returns
// only when ctx is done.
func (u *UserClient) Run(ctx context.Context) error {
	delay := retryFirst

	for {
		conn := u.dial()
		connCtx, cancel := context.WithCancel(ctx)

		u.mu.Lock()
		u.conn, u.raw, u.cancel = conn, conn.API(), cancel
		u.mu.Unlock()
		u.setState(StateConnecting, nil, time.Time{})

		began := u.now()
		err := conn.Run(connCtx, func(ctx context.Context) error {
			status := u.status
			if status == nil {
				status = conn.Auth().Status
			}
			return u.start(ctx, status)
		})
		cancel()

		if ctx.Err() != nil {
			u.setState(StateStopped, ctx.Err(), time.Time{})
			return ctx.Err()
		}

		if u.takeReset() {
			moved, resetErr := resetSession(u.dir)
			if resetErr == nil {
				u.log.Info("account session set aside for a fresh sign-in",
					"account", u.name, "moved_to", filepath.Base(moved))
				delay = retryFirst
				continue
			}
			err = fmt.Errorf("setting the session file aside: %w", resetErr)
		}

		if err == nil {
			err = errors.New("the connection closed")
		}
		if u.now().Sub(began) >= retryStable {
			delay = retryFirst
		}

		u.log.Warn("account connection lost", "account", u.name, "error", err.Error(), "retry_in", delay.String())
		u.setState(StateBroken, err, u.now().Add(delay))

		select {
		case <-ctx.Done():
			u.setState(StateStopped, ctx.Err(), time.Time{})
			return ctx.Err()
		case <-u.after(delay):
		}

		delay = min(delay*2, retryMax)
	}
}

// start is what one connection does once it is up. The status check is passed in so the
// decisions can be tested without a connection.
func (u *UserClient) start(ctx context.Context, status func(context.Context) (*auth.Status, error)) error {
	select {
	case <-u.signal:
	default:
	}

	current, err := status(ctx)
	if err != nil {
		return fmt.Errorf("checking authorization: %w", err)
	}

	if current.Authorized {
		u.setSelf(current.User)
	} else {
		// The connection stays up so the page can sign in over it: a second client on
		// the same session file is exactly what this design rules out.
		u.setState(StateSignIn, nil, time.Time{})

		select {
		case user := <-u.signal:
			u.setSelf(user)
		case <-ctx.Done():
			return ctx.Err()
		}

		// Telegram does not always name the user in the answer to a sign-in; asking again
		// does.
		if u.Self() == nil {
			if again, err := status(ctx); err == nil && again.Authorized {
				u.setSelf(again.User)
			}
		}
	}

	if self := u.Self(); self != nil && u.identified != nil {
		u.identified(self)
	}

	u.setState(StateLoading, nil, time.Time{})

	// Chats are addressed by identifier, and MTProto needs an access hash with it. The
	// hashes arrive with the dialog list, so the list is fetched once per connection and
	// again whenever an identifier is not known.
	if err := u.refresh(ctx); err != nil {
		return fmt.Errorf("reading the dialog list: %w", err)
	}

	u.setState(StateReady, nil, time.Time{})

	<-ctx.Done()
	return ctx.Err()
}

func (u *UserClient) setState(state ConnState, err error, retry time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.state, u.err, u.retry = state, err, retry
	close(u.changed)
	u.changed = make(chan struct{})
}

// setSelf remembers who the session belongs to.
func (u *UserClient) setSelf(user *tg.User) {
	if user == nil {
		return
	}

	u.mu.Lock()
	u.self = user
	u.selfID = user.ID
	u.mu.Unlock()
}

// Self is the user the session belongs to, once known.
func (u *UserClient) Self() *tg.User {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.self
}

func (u *UserClient) takeReset() bool {
	u.mu.Lock()
	defer u.mu.Unlock()

	reset := u.reset
	u.reset = false
	return reset
}

// restartSignIn drops the connection and sets the session file aside before the next one.
// It is how the page answers AUTH_RESTART: the stale attempt is tied to the key in the
// session file, and an unauthorised session file is worth nothing.
func (u *UserClient) restartSignIn() {
	u.mu.Lock()
	u.reset = true
	cancel := u.cancel
	u.mu.Unlock()

	if cancel != nil {
		cancel()
	}
}

// api is the raw client of the current connection.
func (u *UserClient) api() *tg.Client {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.raw
}

// Wait blocks until the account is usable, or until it is clear that it will not be soon.
func (u *UserClient) Wait(ctx context.Context) error {
	timer := time.NewTimer(connectWait)
	defer timer.Stop()

	for {
		u.mu.Lock()
		state, err, retry, changed := u.state, u.err, u.retry, u.changed
		u.mu.Unlock()

		switch state {
		case StateReady:
			return nil
		case StateSignIn:
			return ErrLoginPending
		case StateBroken:
			return fmt.Errorf("the connection to Telegram is down and will be tried again at %s: %w",
				retry.UTC().Format(time.TimeOnly+" MST"), err)
		case StateStopped:
			return errors.New("this account has been stopped")
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("this account is still connecting to Telegram: try again in a moment")
		}
	}
}

// Account is the state of an account in words the page can show. It never carries the
// phone number.
type Account struct {
	State    ConnState
	SignedIn bool
	// ID is the Telegram user the session belongs to, zero until that is known.
	ID       int64
	Name     string
	Username string
	// CanSignIn says the connection is up and waiting for a sign-in.
	CanSignIn bool
	// Problem says what is wrong, when something is.
	Problem string
}

// Handle is how an account is shown and addressed: @username, or the user identifier when
// there is no username, or the server's own key before either is known.
func (a Account) Handle(key string) string {
	switch {
	case a.Username != "":
		return "@" + a.Username
	case a.ID != 0:
		return strconv.FormatInt(a.ID, 10)
	default:
		return key
	}
}

// Account says who the session belongs to and how its connection is.
func (u *UserClient) Account() Account {
	u.mu.Lock()
	defer u.mu.Unlock()

	account := Account{State: u.state}
	if u.self != nil {
		account.ID, account.Name, account.Username = u.self.ID, userName(u.self), u.self.Username
	}

	switch u.state {
	case StateReady, StateLoading:
		account.SignedIn = true
	case StateSignIn:
		account.CanSignIn = true
	case StateBroken:
		account.Problem = fmt.Sprintf("the connection is down (%v); the next attempt is at %s",
			u.err, u.retry.UTC().Format(time.TimeOnly+" MST"))
	case StateStopped:
		account.Problem = "this account has been stopped"
	default:
		account.Problem = "still connecting to Telegram, reload the page in a moment"
	}

	return account
}

// LogOut ends the authorisation on Telegram's side, so the session file left behind is
// worth nothing even if a copy of it survives somewhere.
func (u *UserClient) LogOut(ctx context.Context) error {
	if err := u.Wait(ctx); err != nil {
		return err
	}

	if _, err := u.api().AuthLogOut(ctx); err != nil {
		return fmt.Errorf("signing out: %w", err)
	}
	return nil
}

func (u *UserClient) loadDialogs(ctx context.Context) error {
	var order []int64

	err := query.GetDialogs(u.api()).BatchSize(dialogBatch).
		ForEach(ctx, func(ctx context.Context, elem dialogs.Elem) error {
			entities := elem.Entities
			u.cache.addUsers(usersOf(entities.Users()))
			u.cache.addChats(chatsOf(entities.Chats(), entities.Channels()))

			if dialog, ok := elem.Dialog.(*tg.Dialog); ok {
				if id, err := ChatIDOf(dialog.Peer); err == nil {
					order = append(order, id)
				}
			}
			return nil
		})
	if err != nil {
		return err
	}

	u.mu.Lock()
	u.dialogs = order
	u.mu.Unlock()

	if u.described != nil {
		chats := make([]Chat, 0, len(order))
		for _, id := range order {
			if chat, ok := u.cache.chat(id); ok {
				chats = append(chats, chat)
			}
		}
		u.described(chats)
	}
	return nil
}

// Chats lists what the account can see, as far as the dialog list goes. The access rules
// decide what a caller may do with them; this only answers what exists.
func (u *UserClient) Chats(ctx context.Context) ([]Chat, error) {
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}

	u.cache.mu.RLock()
	chats := make([]Chat, 0, len(u.cache.chats))
	for _, chat := range u.cache.chats {
		chats = append(chats, chat)
	}
	u.cache.mu.RUnlock()

	sort.Slice(chats, func(i, j int) bool { return chats[i].ID < chats[j].ID })
	return chats, nil
}

// Dialogs lists the account's dialogs in Telegram's order, most recent first: what the
// owner sees in their own client, for the page to pick from.
func (u *UserClient) Dialogs(ctx context.Context) ([]Chat, error) {
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}

	u.mu.Lock()
	order := append([]int64(nil), u.dialogs...)
	u.mu.Unlock()

	chats := make([]Chat, 0, len(order))
	for _, id := range order {
		if chat, ok := u.cache.chat(id); ok {
			chats = append(chats, chat)
		}
	}
	return chats, nil
}

// RefreshDialogs reads the dialog list again, so a chat joined or a bot started since the
// connection came up shows on the page without a restart.
func (u *UserClient) RefreshDialogs(ctx context.Context) error {
	if err := u.Wait(ctx); err != nil {
		return err
	}
	if err := u.refresh(ctx); err != nil {
		return fmt.Errorf("reading the dialog list: %w", err)
	}
	return nil
}

// ChatInfo names one chat.
func (u *UserClient) ChatInfo(ctx context.Context, chatID int64) (Chat, error) {
	if err := u.Wait(ctx); err != nil {
		return Chat{}, err
	}

	if _, err := u.resolve(ctx, chatID); err != nil {
		return Chat{}, err
	}

	chat, ok := u.cache.chat(chatID)
	if !ok {
		return Chat{}, fmt.Errorf("chat %d is not known to this account", chatID)
	}

	return chat, nil
}

// resolve turns an identifier into an input peer, refreshing the dialog list once if the
// identifier is new.
func (u *UserClient) resolve(ctx context.Context, chatID int64) (tg.InputPeerClass, error) {
	if peer, ok := u.cache.peer(chatID); ok {
		return peer, nil
	}

	if err := u.refresh(ctx); err != nil {
		return nil, fmt.Errorf("reading the dialog list: %w", err)
	}

	if peer, ok := u.cache.peer(chatID); ok {
		return peer, nil
	}

	return nil, fmt.Errorf("chat %d is not among this account's dialogs: "+
		"the account has to be a member of it, and %s says what the identifier refers to",
		chatID, ChatKindOf(chatID))
}

// HistoryOptions bounds a history read. All zero means the whole chat, oldest message
// first, which is the case this server was written for: a year of one chat, read in
// order.
type HistoryOptions struct {
	// Limit caps the number of messages. Zero means no cap.
	Limit int
	// Since drops messages older than this moment.
	Since time.Time
	// MinID stops at messages up to and including this identifier, for continuing a
	// previous read.
	MinID int
	// OffsetID starts below this identifier, for walking further back.
	OffsetID int
	// ThreadID reads one thread instead of the whole chat: a forum topic by its
	// identifier, or the comments or replies under a message by the message's.
	ThreadID int
}

// Read reads a chat, or one thread of it, oldest message first, and says how the read
// went. With since or min_id and a limit it reads forward from that point: the first
// limit messages after it. Otherwise it reads back from the newest message: with a limit,
// the latest limit messages; without one, everything down to since or min_id.
func (u *UserClient) Read(ctx context.Context, chatID int64, opts HistoryOptions) (HistoryPage, error) {
	if !forwardRead(opts) {
		messages, err := u.History(ctx, chatID, opts)
		return HistoryPage{Messages: messages}, err
	}

	if err := u.Wait(ctx); err != nil {
		return HistoryPage{}, err
	}
	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return HistoryPage{}, err
	}
	page, err := u.readForward(ctx, peer, chatID, opts)
	if err == nil {
		u.completeRich(ctx, peer, page.Messages)
	}
	return page, err
}

// History reads a chat, or one thread of it, back from the newest message, and hands the
// messages over oldest first.
func (u *UserClient) History(ctx context.Context, chatID int64, opts HistoryOptions) ([]Message, error) {
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}

	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return nil, err
	}

	// A topic and a comment thread are both read as the replies to their first message,
	// with the same pages and bounds as the whole chat.
	builder := query.Messages(u.api())
	var iterator *messages.Iterator
	if opts.ThreadID > 0 {
		iterator = builder.GetReplies(peer).MsgID(opts.ThreadID).BatchSize(historyBatch).Iter()
	} else {
		iterator = builder.GetHistory(peer).BatchSize(historyBatch).Iter()
	}
	if opts.OffsetID > 0 {
		iterator = iterator.OffsetID(opts.OffsetID)
	}

	collected := &history{opts: opts}

	for iterator.Next(ctx) {
		elem := iterator.Value()

		raw, ok := elem.Msg.(tg.MessageClass)
		if !ok {
			continue
		}

		message, ok := ConvertMessage(raw, chatID, entitiesOf(elem.Entities))
		if !ok {
			continue
		}

		u.markOutgoing(&message)
		u.link(&message)
		// The first message of a thread is not a reply to anything, and is in the thread
		// all the same.
		if opts.ThreadID > 0 && message.ThreadID == 0 {
			message.ThreadID = opts.ThreadID
		}

		if collected.add(message) {
			break
		}
	}

	if err := iterator.Err(); err != nil {
		// Telegram asked to wait longer than a call waits: what was read is handed over,
		// with where to go on from, rather than thrown away.
		var flood *FloodWaitError
		if errors.As(err, &flood) && len(collected.messages) > 0 {
			read := collected.result()
			return read, &Incomplete{
				Reason:       flood.Error(),
				NextOffsetID: read[0].ID,
				NextMinID:    read[len(read)-1].ID,
			}
		}
		return nil, fmt.Errorf("reading chat %d: %w", chatID, err)
	}

	read := collected.result()
	u.completeRich(ctx, peer, read)
	return read, nil
}

// history collects a chat as it arrives and decides when to stop.
//
// Telegram hands history out newest first, and the bounds are checked here rather than
// passed in the request: min_id and offset_date cover only part of what a caller asks
// for, and stopping early costs one comparison per message.
type history struct {
	opts     HistoryOptions
	messages []Message
}

// add takes one message and reports whether the read is done.
func (h *history) add(message Message) bool {
	if h.opts.MinID > 0 && message.ID <= h.opts.MinID {
		return true
	}
	if !h.opts.Since.IsZero() && message.Date.Before(h.opts.Since) {
		return true
	}

	h.messages = append(h.messages, message)

	return h.opts.Limit > 0 && len(h.messages) >= h.opts.Limit
}

// result hands the messages over in reading order.
func (h *history) result() []Message {
	Reverse(h.messages)
	return h.messages
}

// downloadTarget decides what to download out of a message and where to put it.
func downloadTarget(raw tg.MessageClass, chatID int64, messageID int, dir string) (
	tg.InputFileLocationClass, string, int64, error,
) {
	message, ok := raw.(*tg.Message)
	if !ok || message.Media == nil {
		return nil, "", 0, fmt.Errorf("message %d of chat %d carries no file", messageID, chatID)
	}

	location, name, size, err := FileLocation(message.Media)
	if err != nil {
		return nil, "", 0, fmt.Errorf("message %d of chat %d: %w", messageID, chatID, err)
	}

	return location, filepath.Join(dir, DownloadName(chatID, messageID, name)), size, nil
}

// link gives a message its address in a Telegram client, when its chat has one.
func (u *UserClient) link(message *Message) {
	if chat, ok := u.cache.chat(message.ChatID); ok {
		message.Link = MessageLink(chat, message.ID, message.ThreadID)
	} else {
		message.Link = MessageLink(Chat{ID: message.ChatID}, message.ID, message.ThreadID)
	}
}

// Search looks for text inside one chat, or one thread of it. Search is per chat on
// purpose: a global search would reach chats that are allowed to nobody.
func (u *UserClient) Search(ctx context.Context, chatID int64, text string, limit, threadID int) ([]Message, error) {
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}

	if text == "" {
		return nil, errors.New("search needs a query: use the history tool to read a chat in order")
	}

	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return nil, err
	}

	if limit <= 0 || limit > searchLimit {
		limit = searchLimit
	}

	request := &tg.MessagesSearchRequest{
		Peer:   peer,
		Q:      text,
		Filter: &tg.InputMessagesFilterEmpty{},
		Limit:  limit,
	}
	if threadID > 0 {
		request.SetTopMsgID(threadID)
	}

	result, err := u.api().MessagesSearch(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("searching chat %d: %w", chatID, err)
	}

	messages, err := searchResult(result, chatID)
	if err != nil {
		return nil, err
	}

	for i := range messages {
		u.markOutgoing(&messages[i])
		u.link(&messages[i])
	}
	u.completeRich(ctx, peer, messages)

	return messages, nil
}

// markOutgoing says whether the account itself wrote the message.
func (u *UserClient) markOutgoing(message *Message) {
	u.mu.Lock()
	self := u.selfID
	u.mu.Unlock()

	if self != 0 && message.Author.ID == self {
		message.Outgoing = true
	}
}

// searchResult reads a search answer. Telegram can answer "nothing changed" to a
// request carrying a hash, and this one carries none, so that answer means something
// went wrong rather than that there are no matches.
func searchResult(result tg.MessagesMessagesClass, chatID int64) ([]Message, error) {
	modified, ok := result.AsModified()
	if !ok {
		return nil, fmt.Errorf("searching chat %d: Telegram answered with no results to read", chatID)
	}

	messages := ConvertMessages(modified.GetMessages(), chatID,
		NewEntities(modified.GetUsers(), modified.GetChats()))

	Reverse(messages)
	return messages, nil
}

// Download saves the file attached to a message and returns where it went.
func (u *UserClient) Download(ctx context.Context, chatID int64, messageID int, dir string) (SavedFile, error) {
	if err := u.Wait(ctx); err != nil {
		return SavedFile{}, err
	}

	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return SavedFile{}, err
	}

	raw, err := query.Messages(u.api()).GetMessages(ctx, peer, messageID)
	if err != nil {
		return SavedFile{}, fmt.Errorf("reading message %d of chat %d: %w", messageID, chatID, err)
	}
	if len(raw) == 0 {
		return SavedFile{}, fmt.Errorf("message %d is not in chat %d", messageID, chatID)
	}

	location, path, size, err := downloadTarget(raw[0], chatID, messageID, dir)
	if err != nil {
		return SavedFile{}, err
	}

	u.mu.Lock()
	conn := u.conn
	u.mu.Unlock()

	if _, err := conn.Download(location).ToPath(ctx, path); err != nil {
		return SavedFile{}, fmt.Errorf("downloading the file of message %d: %w", messageID, err)
	}

	return SavedFile{Path: path, Size: size}, nil
}
