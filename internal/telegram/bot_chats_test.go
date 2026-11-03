package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

// chatAPI answers the Bot API calls the chat search makes, and remembers them.
type chatAPI struct {
	mu sync.Mutex
	// members are the chats the bot is in, and their member status.
	members map[int64]string
	// started are the people who started the bot.
	started map[int64]bool
	// updates is what getUpdates answers.
	updates []map[string]any
	// slowDown makes the first n requests answer 429.
	slowDown int
	// broken makes every answer something that is not JSON.
	broken bool

	calls       []string
	updateCalls []map[string]any
}

func (a *chatAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.broken {
		_, _ = w.Write([]byte("<html>"))
		return
	}

	parts := strings.Split(r.URL.Path, "/")
	method := parts[len(parts)-1]
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	a.calls = append(a.calls, method)

	answer := func(result any) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result}) }
	refuse := func(code int, description string, extra map[string]any) {
		envelope := map[string]any{"ok": false, "error_code": code, "description": description}
		if extra != nil {
			envelope["parameters"] = extra
		}
		_ = json.NewEncoder(w).Encode(envelope)
	}

	if a.slowDown > 0 && method != "getMe" {
		a.slowDown--
		refuse(429, "Too Many Requests: retry after 1", map[string]any{"retry_after": 1})
		return
	}

	switch method {
	case "getMe":
		answer(map[string]any{"id": 777000, "is_bot": true, "username": "helper_bot"})
	case "getWebhookInfo":
		answer(map[string]any{"url": ""})
	case "getChatMember":
		chat := int64(body["chat_id"].(float64))
		status, ok := a.members[chat]
		if !ok {
			refuse(400, "Bad Request: chat not found", nil)
			return
		}
		answer(map[string]any{"status": status, "is_member": status == "restricted"})
	case "getChat":
		chat := int64(body["chat_id"].(float64))
		if !a.started[chat] {
			refuse(400, "Bad Request: chat not found", nil)
			return
		}
		answer(map[string]any{"id": chat, "type": "private", "first_name": "Anna"})
	case "getUpdates":
		a.updateCalls = append(a.updateCalls, body)
		answer(a.updates)
	default:
		refuse(404, "method not found", nil)
	}
}

func (a *chatAPI) count(method string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, call := range a.calls {
		if call == method {
			n++
		}
	}
	return n
}

// chatBots is a set with one bot, over the fake API, with a search that does not wait.
func chatBots(t *testing.T, api *chatAPI) (*Bots, string) {
	t.Helper()

	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	dir := t.TempDir()
	bots := NewBots(BotsOptions{SessionDir: dir, BaseURL: server.URL, HTTP: server.Client()})
	bots.interval = time.Millisecond
	bots.after = func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	if _, err := bots.Add(context.Background(), goodToken); err != nil {
		t.Fatal(err)
	}
	return bots, dir
}

func waitSearch(t *testing.T, bots *Bots) (BotChats, Discovery) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		chats, search := bots.Chats(777000)
		if !search.Running {
			return chats, search
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the search did not finish")
	return BotChats{}, Discovery{}
}

// The search asks about every dialog: a person counts when they started the bot, a group
// or channel when the bot is a member, restricted ones only while they are still in it.
func TestDiscoverTheBotsChats(t *testing.T) {
	api := &chatAPI{
		members: map[int64]string{
			-1001: "member", -1002: "administrator", -1003: "left", -1004: "kicked",
			-1005: "restricted", -1006: "creator",
		},
		started:  map[int64]bool{42: true},
		slowDown: 2,
	}
	bots, dir := chatBots(t, api)

	dialogs := []Chat{
		{ID: 42, Kind: ChatKindUser, Title: "Anna"},
		{ID: 43, Kind: ChatKindUser, Title: "Boris"},
		{ID: -1001, Title: "one"}, {ID: -1002, Title: "two"}, {ID: -1003, Title: "three"},
		{ID: -1004, Title: "four"}, {ID: -1005, Title: "five"}, {ID: -1006, Title: "six"},
		{ID: -1007, Title: "seven"},
	}
	if err := bots.Discover(777000, dialogs); err != nil {
		t.Fatalf("Discover: %v", err)
	}

	chats, search := waitSearch(t, bots)
	if search.Error != "" || search.Checked != len(dialogs) || search.Total != len(dialogs) || search.Found != 5 {
		t.Errorf("the search went %+v", search)
	}
	if chats.CheckedAt.IsZero() {
		t.Error("the search did not record when it ran")
	}

	got := map[int64]string{}
	for _, chat := range chats.Chats {
		got[chat.ID] = chat.Source
	}
	want := map[int64]string{42: FoundPrivate, -1001: FoundMember, -1002: FoundMember, -1005: FoundMember, -1006: FoundMember}
	if len(got) != len(want) {
		t.Errorf("found %v, want %v", got, want)
	}
	for id, source := range want {
		if got[id] != source {
			t.Errorf("chat %d found as %q, want %q", id, got[id], source)
		}
	}

	// The list is kept for the next start, readable by this server alone.
	info, err := os.Stat(filepath.Join(dir, BotsDir, "777000"+chatsSuffix))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the list file: %v %v", info, err)
	}
	again := NewBots(BotsOptions{SessionDir: dir})
	if err := again.Load(); err != nil {
		t.Fatalf("Load with a chat list next to the token: %v", err)
	}
	if reloaded, _ := again.Chats(777000); len(reloaded.Chats) != 5 {
		t.Errorf("the list read back has %d chats", len(reloaded.Chats))
	}
}

// A search that is running is not started twice, and an unknown bot has nothing to search.
func TestDiscoverRefusals(t *testing.T) {
	bots, _ := chatBots(t, &chatAPI{})

	if err := bots.Discover(1, nil); err == nil {
		t.Error("an unknown bot was searched")
	}

	bots.mu.Lock()
	bots.bots[777000].discovery.Running = true
	bots.mu.Unlock()
	if err := bots.Discover(777000, nil); err == nil {
		t.Error("a second search started")
	}

	if chats, search := bots.Chats(1); len(chats.Chats) != 0 || search.Running {
		t.Error("an unknown bot has a list")
	}
}

// A Bot API that does not answer stops the search, rather than marking every remaining
// chat as absent; and Telegram asking to slow down for ever stops it too.
func TestDiscoverStopsWhenTheBotAPIFails(t *testing.T) {
	api := &chatAPI{}
	bots, _ := chatBots(t, api)

	api.mu.Lock()
	api.broken = true
	api.mu.Unlock()
	if err := bots.Discover(777000, []Chat{{ID: -1}, {ID: -2}}); err != nil {
		t.Fatal(err)
	}
	if _, search := waitSearch(t, bots); search.Error == "" || search.Checked != 0 {
		t.Errorf("a broken API: %+v", search)
	}

	api.mu.Lock()
	api.broken, api.slowDown = false, 100
	api.mu.Unlock()
	if err := bots.Discover(777000, []Chat{{ID: -1}}); err != nil {
		t.Fatal(err)
	}
	if _, search := waitSearch(t, bots); !strings.Contains(search.Error, "slow down") {
		t.Errorf("endless 429: %+v", search)
	}

	// A search whose context is gone stops as well.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bots.ctx = ctx
	bots.interval = time.Hour
	if err := bots.Discover(777000, []Chat{{ID: -1}}); err != nil {
		t.Fatal(err)
	}
	if _, search := waitSearch(t, bots); search.Error == "" {
		t.Errorf("a cancelled search: %+v", search)
	}
}

// The update queue is looked at without confirming anything: no offset ever goes out, so
// what is waiting stays waiting for the MCP tool.
func TestPeekDoesNotConfirmUpdates(t *testing.T) {
	api := &chatAPI{updates: []map[string]any{
		{"update_id": 10, "message": map[string]any{"message_id": 1, "chat": map[string]any{"id": 42, "type": "private", "first_name": "Anna"}}},
		{"update_id": 11, "channel_post": map[string]any{"message_id": 2, "chat": map[string]any{"id": -1009, "type": "channel", "title": "news"}}},
		{"update_id": 12, "my_chat_member": map[string]any{"chat": map[string]any{"id": -1010, "type": "supergroup", "title": "gone"},
			"new_chat_member": map[string]any{"status": "left"}}},
		{"update_id": 13, "my_chat_member": map[string]any{"chat": map[string]any{"id": -1011, "type": "supergroup", "title": "joined"},
			"new_chat_member": map[string]any{"status": "member"}}},
		{"update_id": 14, "chat_join_request": map[string]any{"chat": map[string]any{"id": -1012, "type": "supergroup", "title": "asked"}}},
		{"update_id": 15, "chat_member": map[string]any{"chat": map[string]any{"id": -1013, "type": "supergroup", "title": "members"}}},
		{"update_id": 16, "poll_answer": map[string]any{}},
	}}
	bots, _ := chatBots(t, api)

	// A chat the bot has since left is taken off the list.
	bots.mu.Lock()
	bots.loadChats(bots.bots[777000])
	bots.bots[777000].chats.Chats = []FoundChat{{Chat: Chat{ID: -1010, Title: "gone"}, Source: FoundMember}}
	bots.mu.Unlock()

	if err := bots.Peek(context.Background(), 777000); err != nil {
		t.Fatalf("Peek: %v", err)
	}

	for _, call := range api.updateCalls {
		if _, ok := call["offset"]; ok {
			t.Errorf("getUpdates was called with an offset: %v", call)
		}
		if _, ok := call["allowed_updates"]; ok {
			t.Errorf("getUpdates changed the bot's allowed updates: %v", call)
		}
	}

	chats, _ := bots.Chats(777000)
	got := map[int64]bool{}
	for _, chat := range chats.Chats {
		got[chat.ID] = true
		if chat.Source != FoundUpdate {
			t.Errorf("chat %d came from %q", chat.ID, chat.Source)
		}
	}
	for _, id := range []int64{42, -1009, -1011, -1012, -1013} {
		if !got[id] {
			t.Errorf("chat %d from the queue is not on the list", id)
		}
	}
	if got[-1010] {
		t.Error("a chat the bot left is still on the list")
	}

	// Looking again changes nothing and writes nothing.
	if err := bots.Peek(context.Background(), 777000); err != nil {
		t.Fatal(err)
	}

	// A search afterwards keeps what the queue showed and the search could not see.
	if err := bots.Discover(777000, nil); err != nil {
		t.Fatal(err)
	}
	if chats, _ := waitSearch(t, bots); len(chats.Chats) != 5 {
		t.Errorf("after a search the list has %d chats", len(chats.Chats))
	}
}

func TestPeekRefusals(t *testing.T) {
	api := &chatAPI{}
	bots, _ := chatBots(t, api)

	if err := bots.Peek(context.Background(), 1); err == nil {
		t.Error("an unknown bot was looked at")
	}

	bots.mu.Lock()
	bots.bots[777000].info.Webhook = "https://hooks.example.com"
	bots.mu.Unlock()
	if err := bots.Peek(context.Background(), 777000); err == nil || !strings.Contains(err.Error(), "webhook") {
		t.Errorf("a bot with a webhook: %v", err)
	}
	if api.count("getUpdates") != 0 {
		t.Error("the queue of a bot with a webhook was read")
	}

	bots.mu.Lock()
	bots.bots[777000].info.Webhook = ""
	bots.mu.Unlock()
	api.mu.Lock()
	api.broken = true
	api.mu.Unlock()
	if err := bots.Peek(context.Background(), 777000); err == nil {
		t.Error("a broken queue was read")
	}
}

func TestRemovingABotRemovesItsChatList(t *testing.T) {
	api := &chatAPI{members: map[int64]string{-1001: "member"}}
	bots, dir := chatBots(t, api)
	if err := bots.Discover(777000, []Chat{{ID: -1001}}); err != nil {
		t.Fatal(err)
	}
	waitSearch(t, bots)

	if err := bots.Remove(777000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, BotsDir, "777000"+chatsSuffix)); !os.IsNotExist(err) {
		t.Errorf("the chat list outlived the bot: %v", err)
	}
}

func TestAnUnreadableChatListIsStartedAfresh(t *testing.T) {
	bots, dir := chatBots(t, &chatAPI{})
	if err := os.WriteFile(filepath.Join(dir, BotsDir, "777000"+chatsSuffix), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if chats, _ := bots.Chats(777000); len(chats.Chats) != 0 {
		t.Error("a broken list was read")
	}
}

// The bot itself, other bots and Telegram's own accounts answer getChat too, and are not
// people who started the bot: they are never asked about, and an old list is cleaned of
// them.
func TestTheSearchLeavesOutBotsAndTelegram(t *testing.T) {
	api := &chatAPI{started: map[int64]bool{42: true, 777000: true, 1271266957: true, 555: true, 9000000001: true}}
	bots, dir := chatBots(t, api)

	if err := bots.Discover(777000, []Chat{
		{ID: 42, Kind: ChatKindUser},
		{ID: 777000, Kind: ChatKindUser, Title: "the bot itself and Telegram"},
		{ID: 1271266957, Kind: ChatKindUser, Title: "Replies"},
		{ID: 555, Kind: ChatKindUser, Title: "another bot", Bot: true},
		{ID: 9000000001, Kind: ChatKindUser, Title: "support", Service: true},
	}); err != nil {
		t.Fatal(err)
	}
	chats, search := waitSearch(t, bots)
	if search.Total != 1 || len(chats.Chats) != 1 || chats.Chats[0].ID != 42 {
		t.Errorf("the search asked about %d and found %+v", search.Total, chats.Chats)
	}

	// A list written before this is cleaned on its first read, and written back.
	raw := `{"chats":[{"id":42,"kind":"user","source":"private"},{"id":777000,"kind":"user","source":"private"},` +
		`{"id":1271266957,"kind":"user","source":"private"},{"id":-1001,"kind":"group","source":"member"}]}`
	if err := os.WriteFile(filepath.Join(dir, BotsDir, "777000"+chatsSuffix), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	again := NewBots(BotsOptions{SessionDir: dir})
	if err := again.Load(); err != nil {
		t.Fatal(err)
	}
	if cleaned, _ := again.Chats(777000); len(cleaned.Chats) != 2 {
		t.Errorf("the old list holds %+v", cleaned.Chats)
	}
	saved, _ := os.ReadFile(filepath.Join(dir, BotsDir, "777000"+chatsSuffix))
	if strings.Contains(string(saved), "1271266957") {
		t.Error("the cleaned list was not written back")
	}

	// The queue does not bring them back either.
	api.mu.Lock()
	api.updates = []map[string]any{
		{"update_id": 1, "message": map[string]any{"message_id": 1, "chat": map[string]any{"id": 777000, "type": "private"}}},
	}
	api.mu.Unlock()
	if err := bots.Peek(context.Background(), 777000); err != nil {
		t.Fatal(err)
	}
	if chats, _ := bots.Chats(777000); len(chats.Chats) != 1 {
		t.Errorf("the queue brought back %+v", chats.Chats)
	}
}

func TestPeopleWhoAreNotPeopleAreMarked(t *testing.T) {
	cache := newPeerCache()
	cache.addUsers([]tg.UserClass{
		&tg.User{ID: 1, FirstName: "Anna"},
		&tg.User{ID: 2, FirstName: "Helper", Bot: true},
		&tg.User{ID: 3, FirstName: "Support", Support: true},
		&tg.User{ID: 777000, FirstName: "Telegram"},
	})

	for id, want := range map[int64][2]bool{1: {false, false}, 2: {true, false}, 3: {false, true}, 777000: {false, true}} {
		chat, _ := cache.chat(UserChatID(id))
		if chat.Bot != want[0] || chat.Service != want[1] {
			t.Errorf("user %d is marked bot=%v service=%v", id, chat.Bot, chat.Service)
		}
	}
}

// Every read of the dialog list is handed on, so the titles and kinds kept with the rules
// follow Telegram: a supergroup is a group, which its identifier alone does not say.
func TestTheDialogListIsDescribed(t *testing.T) {
	invoker := &fakeInvoker{
		t:       t,
		chats:   []tg.ChatClass{&tg.Channel{ID: 1111111111, AccessHash: 7, Title: "Армения | Чат", Megagroup: true}},
		dialogs: []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 1111111111}}},
	}
	client := ready(testClient())
	client.raw = tg.NewClient(invoker)
	var described []Chat
	client.described = func(chats []Chat) { described = chats }

	client.refresh = client.loadDialogs
	if err := client.RefreshDialogs(context.Background()); err != nil {
		t.Fatalf("RefreshDialogs: %v", err)
	}
	if len(described) != 1 || described[0].Kind != ChatKindGroup || described[0].Title != "Армения | Чат" {
		t.Errorf("the dialogs were described as %+v", described)
	}

	client.refresh = func(context.Context) error { return errDown }
	if err := client.RefreshDialogs(context.Background()); err == nil {
		t.Error("a failed refresh was taken for success")
	}
	if err := broken(testClient()).RefreshDialogs(context.Background()); err == nil {
		t.Error("a broken account refreshed")
	}
}

func TestBotErrorWords(t *testing.T) {
	if got := (&BotError{Method: "getChat", Code: 502}).Error(); got != "getChat failed with status 502" {
		t.Errorf("a bare refusal reads %q", got)
	}
}
