package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// Chat identifiers made up for these tests. Negative for a group, positive for a person,
// as Telegram numbers them.
const (
	readableChat = -1001111111111
	writableChat = -1002222222222
	forbidden    = -1003333333333
	botChat      = 424242
)

// The accounts and the bot these tests act as.
const (
	mainAccount  = "global"
	otherAccount = "srb"
	botName      = "@helper_bot"
	botID        = 555
)

type fakeUser struct {
	state    telegram.Account
	chats    []telegram.Chat
	messages []telegram.Message
	saved    telegram.SavedFile
	sent     []telegram.Sent
	err      error

	historyOpts  telegram.HistoryOptions
	searchText   string
	searchLimit  int
	searchThread int
	more         bool
	media        telegram.MediaContent
	mediaOf      int
	raw          any
	rawOf        int
	earlier      []telegram.Message
	earlierErr   error
	lookedUp     [][]int
	topicTitle   string
	topicsOf     int64
	resolved     []string
	sentText     string
	sentPath     string
	count        int
	countErr     error
	counted      []telegram.CountRange

	// latest answers LatestOf and threadLatest ThreadLatest; latestAsked and threadsAsked
	// are what was asked.
	latest       map[int64]telegram.Latest
	latestErr    error
	latestAsked  [][]int64
	threadLatest telegram.Latest
	threadsAsked []int
}

func (f *fakeUser) LatestOf(_ context.Context, chatIDs []int64) (map[int64]telegram.Latest, error) {
	f.latestAsked = append(f.latestAsked, chatIDs)
	if f.latestErr != nil {
		return nil, f.latestErr
	}
	found := map[int64]telegram.Latest{}
	for _, id := range chatIDs {
		if latest, ok := f.latest[id]; ok {
			found[id] = latest
		}
	}
	return found, nil
}

func (f *fakeUser) ThreadLatest(_ context.Context, _ int64, threadID int) (telegram.Latest, error) {
	f.threadsAsked = append(f.threadsAsked, threadID)
	return f.threadLatest, f.latestErr
}

func (f *fakeUser) Account() telegram.Account { return f.state }

func (f *fakeUser) Chats(context.Context) ([]telegram.Chat, error) {
	return f.chats, f.err
}

func (f *fakeUser) ChatInfo(_ context.Context, chatID int64) (telegram.Chat, error) {
	if f.err != nil {
		return telegram.Chat{}, f.err
	}
	return telegram.Chat{ID: chatID, Kind: telegram.ChatKindGroup, Title: "accounting"}, nil
}

func (f *fakeUser) Read(_ context.Context, _ int64, opts telegram.HistoryOptions) (telegram.HistoryPage, error) {
	f.historyOpts = opts
	forward := opts.Limit > 0 && (opts.MinID > 0 || !opts.Since.IsZero())
	return telegram.HistoryPage{Messages: f.messages, Forward: forward, HasMore: forward && f.more}, f.err
}

func (f *fakeUser) Search(_ context.Context, _ int64, text string, limit, thread int) ([]telegram.Message, error) {
	f.searchText, f.searchLimit, f.searchThread = text, limit, thread
	return f.messages, f.err
}

func (f *fakeUser) Count(_ context.Context, _ int64, part telegram.CountRange) (int, error) {
	f.counted = append(f.counted, part)
	return f.count, f.countErr
}

func (f *fakeUser) Media(_ context.Context, _ int64, messageID int) (telegram.MediaContent, error) {
	f.mediaOf = messageID
	return f.media, f.err
}

func (f *fakeUser) Raw(_ context.Context, _ int64, messageID int) (any, error) {
	f.rawOf = messageID
	return f.raw, f.err
}

// MessagesByID answers from the earlier messages the test put there.
func (f *fakeUser) MessagesByID(_ context.Context, _ int64, ids []int) ([]telegram.Message, error) {
	f.lookedUp = append(f.lookedUp, ids)
	if f.earlierErr != nil {
		return nil, f.earlierErr
	}
	var found []telegram.Message
	for _, id := range ids {
		for _, message := range f.earlier {
			if message.ID == id {
				found = append(found, message)
			}
		}
	}
	return found, nil
}

func (f *fakeUser) TopicTitle(context.Context, int64, int) (string, error) {
	return f.topicTitle, nil
}

func (f *fakeUser) Topics(_ context.Context, chatID int64) ([]telegram.Topic, error) {
	f.topicsOf = chatID
	return []telegram.Topic{{ID: 8, Title: "visas"}}, f.err
}

// ResolveChat knows two public chats by username.
func (f *fakeUser) ResolveChat(_ context.Context, ref telegram.ChatRef) (telegram.Chat, error) {
	f.resolved = append(f.resolved, ref.Username)
	switch strings.ToLower(ref.Username) {
	case "accounting":
		return telegram.Chat{ID: readableChat, Kind: telegram.ChatKindGroup, Username: "accounting"}, nil
	case "secret":
		return telegram.Chat{ID: forbidden, Kind: telegram.ChatKindGroup, Username: "secret"}, nil
	default:
		return telegram.Chat{}, errors.New("nobody on Telegram is called @" + ref.Username)
	}
}

func (f *fakeUser) Download(_ context.Context, _ int64, _ int, _ string) (telegram.SavedFile, error) {
	return f.saved, f.err
}

func (f *fakeUser) SendMessage(_ context.Context, chatID int64, text string, _ int) (telegram.Sent, error) {
	f.sentText = text
	sent := telegram.Sent{ChatID: chatID, MessageID: 7}
	f.sent = append(f.sent, sent)
	return sent, f.err
}

func (f *fakeUser) SendFile(_ context.Context, chatID int64, file telegram.OutgoingFile, _ string) (telegram.Sent, error) {
	f.sentPath = file.Path
	sent := telegram.Sent{ChatID: chatID, MessageID: 8}
	f.sent = append(f.sent, sent)
	return sent, f.err
}

type fakeBot struct {
	updates   []telegram.Message
	sent      []telegram.Sent
	sentFiles []telegram.OutgoingFile
	caption   string
	err       error
	textOpts  telegram.TextOptions
	pins      []string
}

func (f *fakeBot) Me(context.Context) (telegram.Chat, error) {
	return telegram.Chat{ID: botID, Kind: telegram.ChatKindUser, Title: "helper bot"}, f.err
}

func (f *fakeBot) ChatInfo(_ context.Context, chatID int64) (telegram.Chat, error) {
	return telegram.Chat{ID: chatID, Kind: telegram.ChatKindUser}, f.err
}

func (f *fakeBot) Updates(context.Context, int, int) ([]telegram.Message, error) {
	return f.updates, f.err
}

func (f *fakeBot) Download(context.Context, string, string) (telegram.SavedFile, error) {
	return telegram.SavedFile{Path: "/downloads/file.pdf"}, f.err
}

func (f *fakeBot) SendMessage(_ context.Context, chatID int64, text string, _ int, opts telegram.TextOptions) (telegram.Sent, error) {
	if err := telegram.CheckText(text, opts); err != nil {
		return telegram.Sent{}, err
	}
	f.textOpts = opts
	sent := telegram.Sent{ChatID: chatID, MessageID: 9}
	f.sent = append(f.sent, sent)
	return sent, f.err
}

func (f *fakeBot) EditMessage(_ context.Context, chatID int64, messageID int, text string, opts telegram.TextOptions) (telegram.Edited, error) {
	f.textOpts = opts
	return telegram.Edited{ChatID: chatID, MessageID: messageID, Unchanged: text == "same"}, f.err
}

func (f *fakeBot) PinMessage(_ context.Context, _ int64, messageID int, silent bool) error {
	f.pins = append(f.pins, fmt.Sprintf("pin %d silent=%v", messageID, silent))
	return f.err
}

func (f *fakeBot) UnpinMessage(_ context.Context, _ int64, messageID int) error {
	f.pins = append(f.pins, fmt.Sprintf("unpin %d", messageID))
	return f.err
}

func (f *fakeBot) SendFile(_ context.Context, chatID int64, file telegram.OutgoingFile, _ string) (telegram.Sent, error) {
	f.sentFiles = append(f.sentFiles, file)
	sent := telegram.Sent{ChatID: chatID, MessageID: 10}
	f.sent = append(f.sent, sent)
	return sent, f.err
}

func (f *fakeBot) SendAlbum(_ context.Context, chatID int64, caption string, files []telegram.OutgoingFile) (telegram.Sent, error) {
	f.caption = caption
	f.sentFiles = append(f.sentFiles, files...)
	sent := telegram.Sent{ChatID: chatID, MessageID: 11}
	f.sent = append(f.sent, sent)
	return sent, f.err
}

// fakeAccounts and fakeBots stand in for the server's sets.
type fakeAccounts map[string]*fakeUser

func (f fakeAccounts) Names() []string {
	names := make([]string, 0, len(f))
	for name := range f {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (f fakeAccounts) Account(ref string) (string, Account, bool) {
	bare := strings.TrimPrefix(ref, "@")
	if user, ok := f[bare]; ok {
		return bare, user, true
	}
	for key, user := range f {
		if user.state.Username != "" && strings.EqualFold(user.state.Username, bare) {
			return key, user, true
		}
	}
	return "", nil, false
}

type fakeBots struct {
	info telegram.Bot
	bot  *fakeBot
	none bool
}

func (f *fakeBots) List() []telegram.Bot {
	if f.none {
		return nil
	}
	return []telegram.Bot{f.info}
}

func (f *fakeBots) Bot(username string) (telegram.Bot, Bot, bool) {
	if f.none || !strings.EqualFold(strings.TrimPrefix(username, "@"), f.info.Username) {
		return telegram.Bot{}, nil, false
	}
	return f.info, f.bot, true
}

// testRules says which chats the main account and the bot may reach. The other account
// may reach nothing.
type testRules struct {
	UserRead, UserWrite, BotRead, BotWrite []int64
}

func testLists() testRules {
	return testRules{
		UserRead:  []int64{readableChat},
		UserWrite: []int64{writableChat},
		BotRead:   []int64{botChat},
		BotWrite:  []int64{botChat},
	}
}

func testOptions(t *testing.T, rules testRules) Options {
	t.Helper()

	store, err := access.Open(filepath.Join(t.TempDir(), access.FileName))
	if err != nil {
		t.Fatal(err)
	}

	set := func(owner access.Owner, mode access.Mode, chats []int64) {
		for _, chat := range chats {
			if _, err := store.Set(owner, chat, mode, "chat "+telegram.ChatKindOf(chat)); err != nil {
				t.Fatal(err)
			}
		}
	}
	set(access.AccountOwner(mainAccount), access.Read, rules.UserRead)
	set(access.AccountOwner(mainAccount), access.Write, rules.UserWrite)
	set(access.BotOwner(botID), access.Read, rules.BotRead)
	set(access.BotOwner(botID), access.Write, rules.BotWrite)

	ready := telegram.Account{State: telegram.StateReady, SignedIn: true, Name: "Anna", Username: "anna"}

	return Options{
		Rules: store,
		Accounts: fakeAccounts{
			mainAccount:  &fakeUser{state: ready},
			otherAccount: &fakeUser{state: telegram.Account{State: telegram.StateSignIn, CanSignIn: true}},
		},
		Bots: &fakeBots{
			info: telegram.Bot{ID: botID, Username: "helper_bot"},
			bot:  &fakeBot{},
		},
		ManageURL: "https://tg.example.com/accounts",
	}
}

// userOf, setUser, botOf and setBot reach the fakes behind the options.
func userOf(opts Options) *fakeUser { return opts.Accounts.(fakeAccounts)[mainAccount] }

func setUser(opts Options, user *fakeUser) {
	user.state = userOf(opts).state
	opts.Accounts.(fakeAccounts)[mainAccount] = user
}

func botOf(opts Options) *fakeBot { return opts.Bots.(*fakeBots).bot }

func setBot(opts Options, bot *fakeBot) { opts.Bots.(*fakeBots).bot = bot }

// request builds a call as the main account and the bot, which is what most tests want;
// a test about the account or bot argument itself builds its own with bare.
func request(arguments map[string]any) mcp.CallToolRequest {
	with := map[string]any{"account": mainAccount, "bot": botName}
	for key, value := range arguments {
		with[key] = value
	}
	return bare(with)
}

func bare(arguments map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: arguments}}
}

func payloadOf(t *testing.T, result *mcp.CallToolResult, target any) {
	t.Helper()

	if result.IsError {
		t.Fatalf("tool answered with an error: %s", textOf(t, result))
	}

	if err := json.Unmarshal([]byte(textOf(t, result)), target); err != nil {
		t.Fatalf("the answer is not JSON: %v (%s)", err, textOf(t, result))
	}
}

func textOf(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()

	if len(result.Content) == 0 {
		t.Fatal("the answer carries no content")
	}

	text, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("the answer carries %T, not text", result.Content[0])
	}

	return text.Text
}

func registeredTools(t *testing.T, opts Options) []string {
	t.Helper()

	srv := server.NewMCPServer("mcp-telegram", "test", server.WithToolCapabilities(true))
	if err := Register(srv, opts); err != nil {
		t.Fatalf("Register: %v", err)
	}

	names := make([]string, 0, len(srv.ListTools()))
	for name := range srv.ListTools() {
		names = append(names, name)
	}
	sort.Strings(names)

	return names
}

// Writing is the whole reason this server exists in the shape it does. A server started
// without --allow-write must not even advertise a tool that writes: an agent calls what
// it can see.
func TestWritingToolsAreAbsentUnlessEnabled(t *testing.T) {
	names := registeredTools(t, testOptions(t, testLists()))

	for _, name := range names {
		if strings.Contains(name, "send") {
			t.Errorf("%s is registered on a read-only server", name)
		}
	}

	for _, expected := range []string{
		"telegram_access_lists",
		"telegram_user_chats",
		"telegram_user_chat_info",
		"telegram_user_history",
		"telegram_user_search",
		"telegram_bot_info",
		"telegram_bot_chat_info",
		"telegram_bot_updates",
	} {
		if !contains(names, expected) {
			t.Errorf("%s is missing from a read-only server (registered: %v)", expected, names)
		}
	}
}

// With the flag on, the writing tools are always there, whatever the rules say right now:
// the rules change on the page while the server runs, and a tool list that changed with
// them would surprise every agent holding the old one.
func TestWritingToolsAppearWithTheFlag(t *testing.T) {
	opts := testOptions(t, testRules{})
	opts.AllowWrite = true

	names := registeredTools(t, opts)

	for _, expected := range []string{
		"telegram_user_send_message",
		"telegram_user_send_file",
		"telegram_bot_send_message",
		"telegram_bot_send_file",
		"telegram_bot_send_album",
		"telegram_bot_edit_message",
		"telegram_bot_pin_message",
		"telegram_bot_unpin_message",
	} {
		if !contains(names, expected) {
			t.Errorf("%s is missing from a server started with writing enabled", expected)
		}
	}
}

// Every tool that acts names who it acts as, and the schema says so.
func TestAccountAndBotAreRequiredInTheSchema(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	opts.DownloadDir = t.TempDir()

	srv := server.NewMCPServer("mcp-telegram", "test", server.WithToolCapabilities(true))
	if err := Register(srv, opts); err != nil {
		t.Fatal(err)
	}

	for name, tool := range srv.ListTools() {
		var want string
		switch {
		case name == "telegram_user_chats", name == "telegram_access_lists":
			continue
		case strings.HasPrefix(name, "telegram_user_"):
			want = "account"
		case strings.HasPrefix(name, "telegram_bot_"):
			want = "bot"
		}
		if !contains(tool.Tool.InputSchema.Required, want) {
			t.Errorf("%s does not require %s: %v", name, want, tool.Tool.InputSchema.Required)
		}
	}
}

// Downloads write to disk, so the directory is configuration and not something a caller
// picks. Without it the tools are not offered.
func TestDownloadToolsNeedADirectory(t *testing.T) {
	names := registeredTools(t, testOptions(t, testLists()))
	if contains(names, "telegram_user_download") || contains(names, "telegram_bot_download") {
		t.Error("a download tool is offered although no directory was configured")
	}

	opts := testOptions(t, testLists())
	opts.DownloadDir = t.TempDir()

	names = registeredTools(t, opts)
	if !contains(names, "telegram_user_download") || !contains(names, "telegram_bot_download") {
		t.Errorf("a download tool is missing although a directory was configured: %v", names)
	}
}

func TestRegisterRefusesAnIncompleteConfiguration(t *testing.T) {
	srv := server.NewMCPServer("mcp-telegram", "test")

	if err := Register(srv, Options{}); err == nil {
		t.Error("Register accepted a configuration with no rules")
	}

	opts := testOptions(t, testLists())
	opts.Bots = nil
	if err := Register(srv, opts); err == nil {
		t.Error("Register accepted a configuration with no bots")
	}
}

// The rules are the answer to "what may I touch", and answering it without calling
// Telegram is what keeps a caller from probing chat identifiers.
func TestAccessListsAnswerFromTheRules(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.DownloadDir = "/downloads"
	r := &registry{opts: opts}

	result, err := r.accessLists(context.Background(), bare(nil))
	if err != nil {
		t.Fatalf("accessLists: %v", err)
	}

	type ref struct {
		ID    int64  `json:"id"`
		Kind  string `json:"kind"`
		Title string `json:"title"`
	}
	var payload struct {
		WriteEnabled bool   `json:"write_enabled"`
		DownloadDir  string `json:"download_dir"`
		ManageURL    string `json:"manage_url"`
		Accounts     []struct {
			Account  string `json:"account"`
			ID       string `json:"id"`
			State    string `json:"state"`
			SignedIn string `json:"signed_in_as"`
			Read     []ref  `json:"read"`
			Write    []ref  `json:"write"`
		} `json:"accounts"`
		Bots []struct {
			Bot   string `json:"bot"`
			ID    int64  `json:"id"`
			Read  []ref  `json:"read"`
			Write []ref  `json:"write"`
		} `json:"bots"`
	}
	payloadOf(t, result, &payload)

	if payload.WriteEnabled {
		t.Error("write_enabled is true on a read-only server")
	}
	if payload.DownloadDir != "/downloads" || payload.ManageURL == "" {
		t.Errorf("download_dir is %q, manage_url %q", payload.DownloadDir, payload.ManageURL)
	}

	if len(payload.Accounts) != 2 || payload.Accounts[0].ID != mainAccount || payload.Accounts[0].Account != "@anna" {
		t.Fatalf("accounts are %+v", payload.Accounts)
	}
	main := payload.Accounts[0]
	if main.State != "ready" || main.SignedIn != "Anna (@anna)" {
		t.Errorf("the main account is reported as %+v", main)
	}
	// The writable chat is readable too, so the read list holds both chats.
	if len(main.Read) != 2 {
		t.Errorf("the account reads %d chats, want 2", len(main.Read))
	}
	if len(main.Write) != 1 || main.Write[0].ID != writableChat || main.Write[0].Title == "" {
		t.Errorf("the account write list is %v", main.Write)
	}
	// From an identifier alone a supergroup cannot be told from a broadcast channel, so
	// both are reported as a channel here.
	for _, chat := range main.Read {
		if chat.Kind != telegram.ChatKindChannel {
			t.Errorf("chat %d is reported as %q", chat.ID, chat.Kind)
		}
	}

	other := payload.Accounts[1]
	if other.ID != otherAccount || other.State != "sign-in" || len(other.Read) != 0 {
		t.Errorf("the other account is reported as %+v", other)
	}

	if len(payload.Bots) != 1 || payload.Bots[0].Bot != botName || payload.Bots[0].ID != botID ||
		len(payload.Bots[0].Write) != 1 {
		t.Errorf("bots are %+v", payload.Bots)
	}
}

// Without the account argument, or with a wrong one, nothing is guessed: the refusal
// lists the names there are.
func TestTheAccountIsNeverGuessed(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	cases := map[string]map[string]any{
		"missing":   {"chat_id": "-1001111111111"},
		"empty":     {"chat_id": "-1001111111111", "account": " "},
		"not there": {"chat_id": "-1001111111111", "account": "work"},
	}
	for name, arguments := range cases {
		result, err := r.userHistory(context.Background(), bare(arguments))
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || !strings.Contains(textOf(t, result), "@anna (global), srb") {
			t.Errorf("%s: %s", name, textOf(t, result))
		}
	}

	// The account is found by its @username, or the username alone, as well as its key.
	for _, ref := range []string{"@anna", "anna", "ANNA", mainAccount} {
		result, err := r.userHistory(context.Background(), bare(map[string]any{"chat_id": "-1001111111111", "account": ref}))
		if err != nil || result.IsError {
			t.Errorf("%q was not taken for the account: %v", ref, err)
		}
	}
	userOf(r.opts).historyOpts = telegram.HistoryOptions{}

	if len(userOf(r.opts).sent) != 0 || userOf(r.opts).historyOpts != (telegram.HistoryOptions{}) {
		t.Error("a call without a valid account reached an account")
	}
}

func TestNoAccountsYet(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.Accounts = fakeAccounts{}
	r := &registry{opts: opts}

	result, err := r.userChatInfo(context.Background(), request(map[string]any{"chat_id": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(textOf(t, result), "tg.example.com") {
		t.Errorf("no accounts: %s", textOf(t, result))
	}

	r.opts.ManageURL = ""
	result, _ = r.userChatInfo(context.Background(), request(map[string]any{"chat_id": "1"}))
	if !result.IsError || !strings.Contains(textOf(t, result), "server's page") {
		t.Errorf("no accounts and no page: %s", textOf(t, result))
	}
}

// Rules are per account: what one account may read, another may not.
func TestRulesArePerAccount(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.userHistory(context.Background(), request(map[string]any{
		"account": otherAccount,
		"chat_id": "-1001111111111",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(textOf(t, result), `account "srb"`) {
		t.Errorf("another account's chat was read: %s", textOf(t, result))
	}
}

func TestReadingRefusesAChatThatIsNotAllowed(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.userHistory(context.Background(), request(map[string]any{
		"chat_id": "-1003333333333",
	}))
	if err != nil {
		t.Fatalf("userHistory: %v", err)
	}

	if !result.IsError {
		t.Fatal("a chat nobody allowed was read")
	}
	if !strings.Contains(textOf(t, result), "not allowed") {
		t.Errorf("the refusal does not say why: %s", textOf(t, result))
	}
}

// A chat that may be read but not written to is refused differently, because the fix is
// different: one is a wrong identifier, the other is a rule to widen.
func TestWritingRefusesAReadOnlyChat(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	result, err := r.userSendMessage(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111",
		"text":    "hello",
	}))
	if err != nil {
		t.Fatalf("userSendMessage: %v", err)
	}

	if !result.IsError {
		t.Fatal("a read-only chat was written to")
	}
	if !strings.Contains(textOf(t, result), "read-only") {
		t.Errorf("the refusal does not say the chat is read-only: %s", textOf(t, result))
	}

	if sent := userOf(opts).sent; len(sent) != 0 {
		t.Errorf("the refusal still reached Telegram: %v", sent)
	}
}

func TestWritingAnAllowedChat(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	result, err := r.userSendMessage(context.Background(), request(map[string]any{
		"chat_id": "-1002222222222",
		"text":    "the invoice is attached",
	}))
	if err != nil {
		t.Fatalf("userSendMessage: %v", err)
	}

	var sent telegram.Sent
	payloadOf(t, result, &sent)

	if sent.ChatID != writableChat || sent.MessageID != 7 {
		t.Errorf("sent is %+v", sent)
	}
	if got := userOf(opts).sentText; got != "the invoice is attached" {
		t.Errorf("the text that went out is %q", got)
	}
}

// A rule changed on the page applies to the very next call: no restart, no stale copy.
func TestRuleChangesApplyAtOnce(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	send := func() bool {
		result, err := r.userSendMessage(context.Background(), request(map[string]any{
			"chat_id": "-1003333333333", "text": "hi",
		}))
		if err != nil {
			t.Fatal(err)
		}
		return !result.IsError
	}

	if send() {
		t.Fatal("a chat with no rule was written to")
	}
	if _, err := opts.Rules.Set(access.AccountOwner(mainAccount), forbidden, access.Write, ""); err != nil {
		t.Fatal(err)
	}
	if !send() {
		t.Error("a chat allowed a moment ago was refused")
	}
	if _, err := opts.Rules.Set(access.AccountOwner(mainAccount), forbidden, access.None, ""); err != nil {
		t.Fatal(err)
	}
	if send() {
		t.Error("a chat taken away a moment ago was written to")
	}
}

func TestHistoryPassesItsBoundsThrough(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	_, err := r.userHistory(context.Background(), request(map[string]any{
		"chat_id":   "-1001111111111",
		"limit":     float64(25),
		"since":     "2026-01-31",
		"min_id":    float64(100),
		"offset_id": float64(900),
	}))
	if err != nil {
		t.Fatalf("userHistory: %v", err)
	}

	got := userOf(opts).historyOpts
	if got.Limit != 25 || got.MinID != 100 || got.OffsetID != 900 {
		t.Errorf("bounds arrived as %+v", got)
	}
	if want := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC); !got.Since.Equal(want) {
		t.Errorf("since arrived as %s, want %s", got.Since, want)
	}
}

func TestHistoryRejectsANonsenseDate(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.userHistory(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111",
		"since":   "last tuesday",
	}))
	if err != nil {
		t.Fatalf("userHistory: %v", err)
	}

	if !result.IsError {
		t.Fatal("an unparsable date was accepted")
	}
}

type chatsPayload struct {
	Accounts []struct {
		Account string `json:"account"`
		ID      string `json:"id"`
		Chats   []struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
			Write bool   `json:"write"`
		} `json:"chats"`
		NotVisible []int64 `json:"not_visible"`
		Error      string  `json:"error"`
	} `json:"accounts"`
}

// The chat list is filtered down to the rules: a caller must not learn about chats it may
// not read, and a chat that is allowed but that the account cannot see is reported so that
// a stale rule is visible.
func TestChatsAreFilteredAndMissingOnesReported(t *testing.T) {
	opts := testOptions(t, testLists())
	setUser(opts, &fakeUser{chats: []telegram.Chat{
		{ID: readableChat, Kind: telegram.ChatKindGroup, Title: "accounting"},
		{ID: forbidden, Kind: telegram.ChatKindGroup, Title: "somebody else's chat"},
	}})
	r := &registry{opts: opts}

	result, err := r.userChats(context.Background(), bare(map[string]any{"account": mainAccount}))
	if err != nil {
		t.Fatalf("userChats: %v", err)
	}

	var payload chatsPayload
	payloadOf(t, result, &payload)

	if len(payload.Accounts) != 1 {
		t.Fatalf("the answer holds %d accounts", len(payload.Accounts))
	}
	got := payload.Accounts[0]
	if len(got.Chats) != 1 || got.Chats[0].ID != readableChat {
		t.Fatalf("the answer holds %+v", got.Chats)
	}
	if got.Chats[0].Write {
		t.Error("a read-only chat is reported as writable")
	}
	if len(got.NotVisible) != 1 || got.NotVisible[0] != writableChat {
		t.Errorf("not_visible is %v, want the chat that is allowed but not in the dialogs", got.NotVisible)
	}
}

// Without an account the chats of every account come back, grouped, and one account
// that is down does not spoil the answer for the others.
func TestChatsOfEveryAccount(t *testing.T) {
	opts := testOptions(t, testLists())
	setUser(opts, &fakeUser{chats: []telegram.Chat{{ID: readableChat, Title: "accounting"}}})
	opts.Accounts.(fakeAccounts)[otherAccount].err = errNoConnection
	if _, err := opts.Rules.Set(access.AccountOwner(otherAccount), readableChat, access.Read, ""); err != nil {
		t.Fatal(err)
	}
	r := &registry{opts: opts}

	result, err := r.userChats(context.Background(), bare(nil))
	if err != nil {
		t.Fatal(err)
	}

	var payload chatsPayload
	payloadOf(t, result, &payload)

	if len(payload.Accounts) != 2 {
		t.Fatalf("the answer holds %d accounts", len(payload.Accounts))
	}
	if payload.Accounts[0].Account != "@anna" || payload.Accounts[0].ID != mainAccount || len(payload.Accounts[0].Chats) != 1 {
		t.Errorf("the main account: %+v", payload.Accounts[0])
	}
	if payload.Accounts[1].ID != otherAccount || payload.Accounts[1].Error == "" {
		t.Errorf("the account that is down: %+v", payload.Accounts[1])
	}

	wrong, _ := r.userChats(context.Background(), bare(map[string]any{"account": "nobody"}))
	if !wrong.IsError {
		t.Error("a wrong account listed chats")
	}
}

// Anyone can write to a bot, so its update queue is the one place where messages from
// chats nobody allowed arrive by themselves.
func TestBotUpdatesDropWhatIsNotAllowed(t *testing.T) {
	opts := testOptions(t, testLists())
	setBot(opts, &fakeBot{updates: []telegram.Message{
		{ID: 1, ChatID: botChat, Text: "from the owner", UpdateID: 10},
		{ID: 2, ChatID: forbidden, Text: "from a stranger", UpdateID: 11},
	}})
	r := &registry{opts: opts}

	result, err := r.botUpdates(context.Background(), request(nil))
	if err != nil {
		t.Fatalf("botUpdates: %v", err)
	}

	var payload struct {
		Count      int `json:"count"`
		Skipped    int `json:"skipped_not_allowed"`
		NextOffset int `json:"next_offset"`
		Messages   []struct {
			ChatID int64  `json:"chat_id"`
			Text   string `json:"text"`
		} `json:"messages"`
	}
	payloadOf(t, result, &payload)

	if payload.Count != 1 || len(payload.Messages) != 1 {
		t.Fatalf("the answer holds %d messages", len(payload.Messages))
	}
	if payload.Messages[0].ChatID != botChat {
		t.Errorf("the answer holds chat %d", payload.Messages[0].ChatID)
	}
	if payload.Skipped != 1 {
		t.Errorf("skipped is %d, want the one message from a chat nobody allowed", payload.Skipped)
	}
	// The offset acknowledges the filtered message too, or it comes back for ever.
	if payload.NextOffset != 12 {
		t.Errorf("next_offset is %d, want 12", payload.NextOffset)
	}
}

func TestChatIDArgument(t *testing.T) {
	cases := []struct {
		name    string
		value   any
		want    int64
		wantErr bool
	}{
		{"group", "-1001111111111", -1001111111111, false},
		{"person", "424242", 424242, false},
		{"spaces around it", "  -1001111111111  ", -1001111111111, false},
		{"a name", "@accounting", 0, true},
		{"zero", "0", 0, true},
		{"missing", nil, 0, true},
		{"a number instead of a string", float64(-100), 0, true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			arguments := map[string]any{}
			if c.value != nil {
				arguments["chat_id"] = c.value
			}

			got, err := chatIDArg(bare(arguments))
			if c.wantErr {
				if err == nil {
					t.Fatalf("chat_id %v was accepted as %d", c.value, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("chat_id %v: %v", c.value, err)
			}
			if got != c.want {
				t.Errorf("chat_id %v parsed as %d, want %d", c.value, got, c.want)
			}
		})
	}
}

func TestDownloadWithoutADirectory(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.userDownload(context.Background(), request(map[string]any{
		"chat_id":    "-1001111111111",
		"message_id": float64(5),
	}))
	if err != nil {
		t.Fatalf("userDownload: %v", err)
	}

	if !result.IsError {
		t.Fatal("a download was attempted with no directory configured")
	}
	if !strings.Contains(textOf(t, result), "--download-dir") {
		t.Errorf("the refusal does not say what is missing: %s", textOf(t, result))
	}
}

func TestFailuresFromTelegramComeBackAsToolErrors(t *testing.T) {
	opts := testOptions(t, testLists())
	setUser(opts, &fakeUser{err: errors.New("chat 1 is not among this account's dialogs")})
	r := &registry{opts: opts}

	result, err := r.userChatInfo(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111",
	}))
	if err != nil {
		t.Fatalf("userChatInfo returned a protocol error instead of a tool error: %v", err)
	}
	if !result.IsError {
		t.Error("a failure from Telegram was reported as success")
	}
}

// One thread is read by thread_id, or by a link to a message or topic given as chat_id.
// The access check is on the chat the link leads to.
func TestReadingOneThread(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	cases := []struct {
		name   string
		args   map[string]any
		thread int
	}{
		{"by thread_id", map[string]any{"chat_id": "-1001111111111", "thread_id": float64(8)}, 8},
		{"by a link to a topic", map[string]any{"chat_id": "https://t.me/accounting/8"}, 8},
		{"by a link to a message in a topic", map[string]any{"chat_id": "https://t.me/accounting/8/352310"}, 8},
		{"by a private link", map[string]any{"chat_id": "t.me/c/1111111111/55"}, 55},
		{"thread_id over the link", map[string]any{"chat_id": "https://t.me/accounting/8", "thread_id": float64(9)}, 9},
		{"by @username, whole chat", map[string]any{"chat_id": "@accounting"}, 0},
	}
	for _, c := range cases {
		result, err := r.userHistory(context.Background(), request(c.args))
		if err != nil || result.IsError {
			t.Errorf("%s: %v %s", c.name, err, textOf(t, result))
			continue
		}
		if got := userOf(opts).historyOpts.ThreadID; got != c.thread {
			t.Errorf("%s: read thread %d, want %d", c.name, got, c.thread)
		}
	}

	if result, _ := r.userSearch(context.Background(), request(map[string]any{
		"chat_id": "https://t.me/accounting/8", "query": "visa",
	})); result.IsError || userOf(opts).searchThread != 8 {
		t.Errorf("a search in a topic asked for thread %d", userOf(opts).searchThread)
	}

	refusals := map[string]map[string]any{
		"a chat nobody allowed":  {"chat_id": "https://t.me/secret/5"},
		"an unknown username":    {"chat_id": "https://t.me/nobody_here/5"},
		"an invite link":         {"chat_id": "https://t.me/+AbCdEfGh12345"},
		"something else":         {"chat_id": "https://example.com/x"},
		"a negative thread":      {"chat_id": "-1001111111111", "thread_id": float64(-1)},
		"a private link refused": {"chat_id": "t.me/c/3333333333/1"},
	}
	for name, args := range refusals {
		if result, err := r.userHistory(context.Background(), request(args)); err != nil || !result.IsError {
			t.Errorf("%s was read", name)
		}
	}
}

// A history Telegram cut short comes back with what was read and where to go on from,
// rather than as a failure that throws it away.
func TestAnIncompleteHistory(t *testing.T) {
	opts := testOptions(t, testLists())
	setUser(opts, &fakeUser{
		messages: []telegram.Message{{ID: 401}, {ID: 500}},
		err:      &telegram.Incomplete{Reason: "Telegram asks to wait 300 s", NextOffsetID: 401, NextMinID: 500},
	})
	r := &registry{opts: opts}

	result, err := r.userHistory(context.Background(), request(map[string]any{"chat_id": "-1001111111111"}))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Count        int    `json:"count"`
		Incomplete   bool   `json:"incomplete"`
		Reason       string `json:"reason"`
		NextOffsetID int    `json:"next_offset_id"`
		NextMinID    int    `json:"next_min_id"`
	}
	payloadOf(t, result, &payload)
	if !payload.Incomplete || payload.Count != 2 || payload.NextOffsetID != 401 || payload.NextMinID != 500 ||
		!strings.Contains(payload.Reason, "300 s") {
		t.Errorf("the answer is %+v", payload)
	}
}

// A read from a point with a cap says it went forward, whether more follows, and where to
// go on from; a read with a cap alone is the latest messages.
func TestReadingForwardFromAPoint(t *testing.T) {
	opts := testOptions(t, testLists())
	setUser(opts, &fakeUser{messages: []telegram.Message{{ID: 10}, {ID: 11}}, more: true})
	r := &registry{opts: opts}

	type answer struct {
		Order     string `json:"order"`
		HasMore   *bool  `json:"has_more"`
		NextMinID int    `json:"next_min_id"`
	}

	var forward answer
	result, _ := r.userHistory(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111", "since": "2026-10-31", "limit": float64(500),
	}))
	payloadOf(t, result, &forward)
	if forward.Order != "first_after" || forward.HasMore == nil || !*forward.HasMore || forward.NextMinID != 11 {
		t.Errorf("a forward read answered %+v", forward)
	}

	var latest answer
	result, _ = r.userHistory(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "limit": float64(5)}))
	payloadOf(t, result, &latest)
	if latest.Order != "latest" || latest.HasMore != nil || latest.NextMinID != 0 {
		t.Errorf("a latest read answered %+v", latest)
	}

	// An empty read is a list, not nothing.
	setUser(opts, &fakeUser{})
	result, _ = r.userHistory(context.Background(), request(map[string]any{"chat_id": "-1001111111111"}))
	if !strings.Contains(textOf(t, result), `"messages":[]`) {
		t.Errorf("an empty read: %s", textOf(t, result))
	}
}

// Writing takes the chat identifier only: a message sent by a link to a topic would land
// outside the topic.
func TestWritingTakesNoLinks(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	result, _ := r.userSendMessage(context.Background(), request(map[string]any{
		"chat_id": "https://t.me/c/2222222222/5", "text": "hi",
	}))
	if !result.IsError || len(userOf(opts).sent) != 0 {
		t.Error("a message was sent by a link")
	}
}

func TestTopicsTool(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	result, err := r.userTopics(context.Background(), request(map[string]any{"chat_id": "https://t.me/accounting"}))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		ChatID int64            `json:"chat_id"`
		Count  int              `json:"count"`
		Topics []telegram.Topic `json:"topics"`
	}
	payloadOf(t, result, &payload)
	if payload.ChatID != readableChat || payload.Count != 1 || payload.Topics[0].ID != 8 {
		t.Errorf("the topics are %+v", payload)
	}

	if result, _ := r.userTopics(context.Background(), request(map[string]any{"chat_id": "-1003333333333"})); !result.IsError {
		t.Error("the topics of a chat nobody allowed were listed")
	}

	setUser(opts, &fakeUser{err: errors.New("chat is not a forum")})
	if result, _ := r.userTopics(context.Background(), request(map[string]any{"chat_id": "-1001111111111"})); !result.IsError {
		t.Error("a failure came back as topics")
	}

	if !contains(registeredTools(t, testOptions(t, testLists())), "telegram_user_topics") {
		t.Error("the topics tool is not registered")
	}
}

func TestSearchNeedsAQuery(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.userSearch(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111",
	}))
	if err != nil {
		t.Fatalf("userSearch: %v", err)
	}
	if !result.IsError {
		t.Error("a search with no query was accepted")
	}
}

func TestUserChatInfo(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.userChatInfo(context.Background(), request(map[string]any{"chat_id": "-1001111111111"}))
	if err != nil {
		t.Fatal(err)
	}
	var chat telegram.Chat
	payloadOf(t, result, &chat)
	if chat.ID != readableChat {
		t.Errorf("chat is %+v", chat)
	}
}

func TestTheAdaptersReachTheRealSets(t *testing.T) {
	dir := t.TempDir()
	accounts := Accounts(telegram.NewAccounts(telegram.AccountsOptions{SessionDir: dir}))
	if len(accounts.Names()) != 0 {
		t.Error("an empty set has accounts")
	}
	if _, _, ok := accounts.Account("global"); ok {
		t.Error("an empty set found an account")
	}

	bots := Bots(telegram.NewBots(telegram.BotsOptions{SessionDir: dir}))
	if len(bots.List()) != 0 {
		t.Error("an empty set has bots")
	}
	if _, _, ok := bots.Bot("@x"); ok {
		t.Error("an empty set found a bot")
	}
}

// errNoConnection stands in for anything Telegram or the network can do to a call.
var errNoConnection = errors.New("no connection to Telegram")

func contains(names []string, name string) bool {
	for _, item := range names {
		if item == name {
			return true
		}
	}
	return false
}
