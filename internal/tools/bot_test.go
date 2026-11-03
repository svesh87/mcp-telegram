package tools

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

func TestBotInfo(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.botInfo(context.Background(), request(nil))
	if err != nil {
		t.Fatalf("botInfo: %v", err)
	}

	var chat telegram.Chat
	payloadOf(t, result, &chat)

	if chat.Title != "helper bot" {
		t.Errorf("the bot is described as %+v", chat)
	}
}

func TestBotChatInfoFollowsTheList(t *testing.T) {
	r := &registry{opts: testOptions(t, testLists())}

	result, err := r.botChatInfo(context.Background(), request(map[string]any{"chat_id": "424242"}))
	if err != nil {
		t.Fatalf("botChatInfo: %v", err)
	}

	var chat telegram.Chat
	payloadOf(t, result, &chat)
	if chat.ID != botChat {
		t.Errorf("the chat is %+v", chat)
	}

	refused, err := r.botChatInfo(context.Background(), request(map[string]any{"chat_id": "-1003333333333"}))
	if err != nil {
		t.Fatalf("botChatInfo: %v", err)
	}
	if !refused.IsError {
		t.Error("the bot answered about a chat nobody allowed")
	}

	broken, err := r.botChatInfo(context.Background(), request(nil))
	if err != nil {
		t.Fatalf("botChatInfo: %v", err)
	}
	if !broken.IsError {
		t.Error("a call with no chat identifier was accepted")
	}
}

func TestBotWriting(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	invoice := tempFile(t, "invoice.pdf")

	result, err := r.botSendMessage(context.Background(), request(map[string]any{
		"chat_id": "424242",
		"text":    "the documents are ready",
	}))
	if err != nil {
		t.Fatalf("botSendMessage: %v", err)
	}

	var sent telegram.Sent
	payloadOf(t, result, &sent)
	if sent.MessageID != 9 {
		t.Errorf("sent is %+v", sent)
	}

	fileResult, err := r.botSendFile(context.Background(), request(map[string]any{
		"chat_id": "424242",
		"path":    invoice,
	}))
	if err != nil {
		t.Fatalf("botSendFile: %v", err)
	}
	payloadOf(t, fileResult, &sent)
	if sent.MessageID != 10 {
		t.Errorf("sent is %+v", sent)
	}

	// A chat in no write list is refused before anything leaves the machine.
	refused, err := r.botSendMessage(context.Background(), request(map[string]any{
		"chat_id": "-1003333333333",
		"text":    "hello",
	}))
	if err != nil {
		t.Fatalf("botSendMessage: %v", err)
	}
	if !refused.IsError {
		t.Fatal("the bot wrote to a chat in no write list")
	}

	if sender := botOf(opts); len(sender.sent) != 2 {
		t.Errorf("%d messages went out, want the refused one to have stopped here", len(sender.sent))
	}
}

func TestBotWritingNeedsItsArguments(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	noText, err := r.botSendMessage(context.Background(), request(map[string]any{"chat_id": "424242"}))
	if err != nil {
		t.Fatalf("botSendMessage: %v", err)
	}
	if !noText.IsError {
		t.Error("a message with no text was accepted")
	}

	noPath, err := r.botSendFile(context.Background(), request(map[string]any{"chat_id": "424242"}))
	if err != nil {
		t.Fatalf("botSendFile: %v", err)
	}
	if !noPath.IsError {
		t.Error("a file with neither a path nor content was accepted")
	}

	noChat, err := r.botSendFile(context.Background(), request(map[string]any{"path": tempFile(t, "a.pdf")}))
	if err != nil {
		t.Fatalf("botSendFile: %v", err)
	}
	if !noChat.IsError {
		t.Error("a file with no chat was accepted")
	}
}

func TestBotDownload(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.DownloadDir = t.TempDir()
	r := &registry{opts: opts}

	result, err := r.botDownload(context.Background(), request(map[string]any{"file_id": "abc"}))
	if err != nil {
		t.Fatalf("botDownload: %v", err)
	}

	var saved telegram.SavedFile
	payloadOf(t, result, &saved)
	if saved.Path == "" {
		t.Error("the answer does not say where the file went")
	}

	noID, err := r.botDownload(context.Background(), request(nil))
	if err != nil {
		t.Fatalf("botDownload: %v", err)
	}
	if !noID.IsError {
		t.Error("a download with no file identifier was accepted")
	}

	// And without a configured directory the tool refuses even with a valid identifier.
	without := &registry{opts: testOptions(t, testLists())}
	refused, err := without.botDownload(context.Background(), request(map[string]any{"file_id": "abc"}))
	if err != nil {
		t.Fatalf("botDownload: %v", err)
	}
	if !refused.IsError {
		t.Error("a download was attempted with no directory configured")
	}
}

// The bot queue can be empty, and an empty answer must not look like a filtered one.
func TestBotUpdatesWhenTheQueueIsEmpty(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	result, err := r.botUpdates(context.Background(), request(nil))
	if err != nil {
		t.Fatalf("botUpdates: %v", err)
	}

	var payload struct {
		Count      int `json:"count"`
		Skipped    int `json:"skipped_not_allowed"`
		NextOffset int `json:"next_offset"`
	}
	payloadOf(t, result, &payload)

	if payload.Count != 0 || payload.Skipped != 0 || payload.NextOffset != 0 {
		t.Errorf("an empty queue answered %+v", payload)
	}
}

func TestUserDownloadAndSendFile(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	opts.DownloadDir = t.TempDir()
	setUser(opts, &fakeUser{saved: telegram.SavedFile{Path: "/downloads/invoice.pdf", Size: 10}})
	r := &registry{opts: opts}

	invoice := tempFile(t, "invoice.pdf")

	result, err := r.userDownload(context.Background(), request(map[string]any{
		"chat_id":    "-1001111111111",
		"message_id": float64(512),
	}))
	if err != nil {
		t.Fatalf("userDownload: %v", err)
	}

	var saved telegram.SavedFile
	payloadOf(t, result, &saved)
	if saved.Path != "/downloads/invoice.pdf" {
		t.Errorf("the answer says %+v", saved)
	}

	noMessage, err := r.userDownload(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111",
	}))
	if err != nil {
		t.Fatalf("userDownload: %v", err)
	}
	if !noMessage.IsError {
		t.Error("a download with no message identifier was accepted")
	}

	sentResult, err := r.userSendFile(context.Background(), request(map[string]any{
		"chat_id": "-1002222222222",
		"path":    invoice,
		"caption": "for January",
	}))
	if err != nil {
		t.Fatalf("userSendFile: %v", err)
	}

	var sent telegram.Sent
	payloadOf(t, sentResult, &sent)
	if sent.MessageID != 8 {
		t.Errorf("sent is %+v", sent)
	}
	if got := userOf(opts).sentPath; got != invoice {
		t.Errorf("the path that went out is %q", got)
	}

	refused, err := r.userSendFile(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111",
		"path":    invoice,
	}))
	if err != nil {
		t.Fatalf("userSendFile: %v", err)
	}
	if !refused.IsError {
		t.Error("a file went to a read-only chat")
	}

	noPath, err := r.userSendFile(context.Background(), request(map[string]any{
		"chat_id": "-1002222222222",
	}))
	if err != nil {
		t.Fatalf("userSendFile: %v", err)
	}
	if !noPath.IsError {
		t.Error("a file with neither a path nor content was accepted")
	}
}

func TestUserSendMessageNeedsText(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	result, err := r.userSendMessage(context.Background(), request(map[string]any{
		"chat_id": "-1002222222222",
	}))
	if err != nil {
		t.Fatalf("userSendMessage: %v", err)
	}
	if !result.IsError {
		t.Error("a message with no text was accepted")
	}

	noChat, err := r.userSendMessage(context.Background(), request(map[string]any{"text": "hello"}))
	if err != nil {
		t.Fatalf("userSendMessage: %v", err)
	}
	if !noChat.IsError {
		t.Error("a message with no chat was accepted")
	}
}

func TestSearchAndChatsPassFailuresOn(t *testing.T) {
	opts := testOptions(t, testLists())
	failing := &fakeUser{err: errNoConnection}
	setUser(opts, failing)
	r := &registry{opts: opts}

	for name, call := range map[string]func() (bool, error){
		"search": func() (bool, error) {
			result, err := r.userSearch(context.Background(), request(map[string]any{
				"chat_id": "-1001111111111", "query": "invoice",
			}))
			return result.IsError, err
		},
		"history": func() (bool, error) {
			result, err := r.userHistory(context.Background(), request(map[string]any{
				"chat_id": "-1001111111111",
			}))
			return result.IsError, err
		},
		"download": func() (bool, error) {
			withDir := &registry{opts: opts}
			withDir.opts.DownloadDir = t.TempDir()
			result, err := withDir.userDownload(context.Background(), request(map[string]any{
				"chat_id": "-1001111111111", "message_id": float64(1),
			}))
			return result.IsError, err
		},
		"bot updates": func() (bool, error) {
			bot := &registry{opts: testOptions(t, testLists())}
			setBot(bot.opts, &fakeBot{err: errNoConnection})
			result, err := bot.botUpdates(context.Background(), request(nil))
			return result.IsError, err
		},
		"bot info": func() (bool, error) {
			bot := &registry{opts: testOptions(t, testLists())}
			setBot(bot.opts, &fakeBot{err: errNoConnection})
			result, err := bot.botInfo(context.Background(), request(nil))
			return result.IsError, err
		},
		"bot chat info": func() (bool, error) {
			bot := &registry{opts: testOptions(t, testLists())}
			setBot(bot.opts, &fakeBot{err: errNoConnection})
			result, err := bot.botChatInfo(context.Background(), request(map[string]any{"chat_id": "424242"}))
			return result.IsError, err
		},
		"bot download": func() (bool, error) {
			bot := &registry{opts: testOptions(t, testLists())}
			bot.opts.DownloadDir = t.TempDir()
			setBot(bot.opts, &fakeBot{err: errNoConnection})
			result, err := bot.botDownload(context.Background(), request(map[string]any{"file_id": "x"}))
			return result.IsError, err
		},
	} {
		isError, err := call()
		if err != nil {
			t.Errorf("%s returned a protocol error: %v", name, err)
		}
		if !isError {
			t.Errorf("%s reported a broken connection as success", name)
		}
	}
}

// A search does reach Telegram, so the query and the limit have to arrive unchanged.
func TestSearchArgumentsArrive(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	if _, err := r.userSearch(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111",
		"query":   "invoice",
		"limit":   float64(5),
	})); err != nil {
		t.Fatalf("userSearch: %v", err)
	}

	reader := userOf(opts)
	if reader.searchText != "invoice" || reader.searchLimit != 5 {
		t.Errorf("the search arrived as %q with limit %d", reader.searchText, reader.searchLimit)
	}
}

// The bot argument is never guessed either, and a bot with a webhook is left to the
// program it belongs to.
func TestTheBotIsNeverGuessed(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	for name, arguments := range map[string]map[string]any{
		"missing":   {},
		"not there": {"bot": "@other_bot"},
	} {
		result, err := r.botInfo(context.Background(), bare(arguments))
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || !strings.Contains(textOf(t, result), botName) {
			t.Errorf("%s: %s", name, textOf(t, result))
		}
	}

	// Any spelling of the username finds it.
	if result, _ := r.botInfo(context.Background(), bare(map[string]any{"bot": "Helper_Bot"})); result.IsError {
		t.Errorf("the username without @: %s", textOf(t, result))
	}

	opts.Bots.(*fakeBots).info.Webhook = "https://hooks.example.com"
	result, _ := r.botUpdates(context.Background(), request(nil))
	if !result.IsError || !strings.Contains(textOf(t, result), "webhook") {
		t.Errorf("a bot with a webhook: %s", textOf(t, result))
	}

	opts.Bots.(*fakeBots).none = true
	result, _ = r.botInfo(context.Background(), request(nil))
	if !result.IsError || !strings.Contains(textOf(t, result), "no bots yet") {
		t.Errorf("no bots: %s", textOf(t, result))
	}
}

// A bot's rules are its own: the account's chats are not the bot's.
func TestBotRulesAreTheBotsOwn(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	result, _ := r.botSendMessage(context.Background(), request(map[string]any{
		"chat_id": "-1002222222222", "text": "hi",
	}))
	if !result.IsError || !strings.Contains(textOf(t, result), botName) {
		t.Errorf("the bot wrote to the account's chat: %s", textOf(t, result))
	}

	if _, err := opts.Rules.Set(access.BotOwner(botID), writableChat, access.Write, ""); err != nil {
		t.Fatal(err)
	}
	if result, _ := r.botSendMessage(context.Background(), request(map[string]any{
		"chat_id": "-1002222222222", "text": "hi",
	})); result.IsError {
		t.Errorf("a chat allowed for the bot was refused: %s", textOf(t, result))
	}
}

// tempFile writes a file to send, since a path argument is checked before anything is
// sent.
func tempFile(t *testing.T, name string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("%PDF-1.4 pretend"), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}

	return path
}

// A script sending its own bytes never hands the file system to the server, and the
// monthly bundle goes out as one album so it can be forwarded on in one piece.
func TestBotSendAlbumFromContent(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	result, err := r.botSendAlbum(context.Background(), request(map[string]any{
		"chat_id": "424242",
		"caption": "statements and invoices for January",
		"files": []any{
			map[string]any{
				"file_name":      "statement.pdf",
				"content_base64": base64.StdEncoding.EncodeToString([]byte("%PDF statement")),
			},
			map[string]any{"path": tempFile(t, "invoice.pdf")},
		},
	}))
	if err != nil {
		t.Fatalf("botSendAlbum: %v", err)
	}

	var sent telegram.Sent
	payloadOf(t, result, &sent)
	if sent.MessageID != 11 {
		t.Errorf("sent is %+v", sent)
	}

	sender := botOf(opts)
	if len(sender.sentFiles) != 2 {
		t.Fatalf("%d files went out", len(sender.sentFiles))
	}
	if string(sender.sentFiles[0].Content) != "%PDF statement" {
		t.Errorf("the first file carried %q", sender.sentFiles[0].Content)
	}
	if sender.caption != "statements and invoices for January" {
		t.Errorf("the caption is %q", sender.caption)
	}
}

func TestBotSendAlbumRefusesNonsense(t *testing.T) {
	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}

	cases := map[string]map[string]any{
		"no files at all":           {"chat_id": "424242"},
		"files is not a list":       {"chat_id": "424242", "files": "invoice.pdf"},
		"an entry is not an object": {"chat_id": "424242", "files": []any{"invoice.pdf"}},
		"content that is not base64": {"chat_id": "424242", "files": []any{
			map[string]any{"file_name": "a.pdf", "content_base64": "not base64 at all!"},
		}},
		"content with no name": {"chat_id": "424242", "files": []any{
			map[string]any{"content_base64": base64.StdEncoding.EncodeToString([]byte("x"))},
		}},
		"a path and content together": {"chat_id": "424242", "files": []any{
			map[string]any{
				"path":           tempFile(t, "both.pdf"),
				"content_base64": base64.StdEncoding.EncodeToString([]byte("x")),
			},
		}},
		"a chat in no write list": {"chat_id": "-1003333333333", "files": []any{
			map[string]any{"file_name": "a.pdf", "content_base64": base64.StdEncoding.EncodeToString([]byte("x"))},
		}},
	}

	for name, arguments := range cases {
		t.Run(name, func(t *testing.T) {
			result, err := r.botSendAlbum(context.Background(), request(arguments))
			if err != nil {
				t.Fatalf("botSendAlbum: %v", err)
			}
			if !result.IsError {
				t.Error("it was accepted")
			}
		})
	}
}

// A channel digest: formatted, edited in place, pinned quietly. All of it only where the
// bot may write, and only on a server started with writing enabled.
func TestBotDigestTools(t *testing.T) {
	readOnly := registeredTools(t, testOptions(t, testLists()))
	for _, name := range []string{"telegram_bot_edit_message", "telegram_bot_pin_message", "telegram_bot_unpin_message"} {
		if contains(readOnly, name) {
			t.Errorf("%s is there without --allow-write", name)
		}
	}

	opts := testOptions(t, testLists())
	opts.AllowWrite = true
	r := &registry{opts: opts}
	bot := botOf(opts)

	result, text := call(t, r.botSendMessage, map[string]any{"chat_id": "424242", "text": "<b>Digest</b>",
		"parse_mode": "html"})
	if result.IsError || !strings.Contains(text, `"message_id":9`) || bot.textOpts.ParseMode != "HTML" ||
		!bot.textOpts.DisableLinkPreview {
		t.Errorf("a formatted message: %s, %+v", text, bot.textOpts)
	}
	if _, text := call(t, r.botSendMessage, map[string]any{"chat_id": "424242", "text": "<b>Digest",
		"parse_mode": "HTML"}); !strings.Contains(text, "never closed") {
		t.Errorf("broken HTML: %s", text)
	}
	if _, text := call(t, r.botSendMessage, map[string]any{"chat_id": "424242", "text": "x",
		"parse_mode": "MarkdownV2"}); !strings.Contains(text, "not supported") {
		t.Errorf("another parse mode: %s", text)
	}
	if _, text := call(t, r.botSendMessage, map[string]any{"chat_id": "424242", "text": strings.Repeat("a", 5000)}); !strings.Contains(text, "5000 characters") {
		t.Errorf("a long text: %s", text)
	}
	if result, _ := call(t, r.botSendMessage, map[string]any{"chat_id": "424242", "text": "https://x.example",
		"parse_mode": "HTML", "disable_link_preview": false}); result.IsError || bot.textOpts.DisableLinkPreview {
		t.Error("the link preview could not be kept")
	}
	if call(t, r.botSendMessage, map[string]any{"chat_id": "424242", "text": "plain"}); bot.textOpts.DisableLinkPreview {
		t.Error("a plain message lost its preview")
	}

	result, text = call(t, r.botEditMessage, map[string]any{"chat_id": "424242", "message_id": float64(9), "text": "new",
		"parse_mode": "HTML"})
	if result.IsError || !strings.Contains(text, `"message_id":9`) || strings.Contains(text, "unchanged") {
		t.Errorf("an edit: %s", text)
	}
	if _, text := call(t, r.botEditMessage, map[string]any{"chat_id": "424242", "message_id": float64(9), "text": "same"}); !strings.Contains(text, `"unchanged":true`) {
		t.Errorf("an edit to the same text: %s", text)
	}
	for _, args := range []map[string]any{
		{"chat_id": "-1003333333333", "message_id": float64(9), "text": "x"},
		{"chat_id": "424242", "text": "x"},
		{"chat_id": "424242", "message_id": float64(9)},
		{"chat_id": "424242", "message_id": float64(9), "text": "x", "parse_mode": "md"},
	} {
		if result, _ := call(t, r.botEditMessage, args); !result.IsError {
			t.Errorf("an edit with %v went through", args)
		}
	}

	if result, text := call(t, r.botPinMessage, map[string]any{"chat_id": "424242", "message_id": float64(9)}); result.IsError ||
		!strings.Contains(text, `"pinned":true`) {
		t.Errorf("a pin: %s", text)
	}
	if result, _ := call(t, r.botPinMessage, map[string]any{"chat_id": "424242", "message_id": float64(9), "silent": false}); result.IsError {
		t.Error("a loud pin failed")
	}
	if result, text := call(t, r.botUnpinMessage, map[string]any{"chat_id": "424242"}); result.IsError || !strings.Contains(text, `"pinned":false`) {
		t.Errorf("an unpin: %s", text)
	}
	if got := strings.Join(bot.pins, "; "); got != "pin 9 silent=true; pin 9 silent=false; unpin 0" {
		t.Errorf("the pins were %s", got)
	}
	for handler, args := range map[string]map[string]any{
		"pin no chat":   {"chat_id": "-1003333333333", "message_id": float64(9)},
		"pin no id":     {"chat_id": "424242"},
		"unpin no chat": {"chat_id": "-1003333333333"},
	} {
		h := r.botPinMessage
		if strings.HasPrefix(handler, "unpin") {
			h = r.botUnpinMessage
		}
		if result, _ := call(t, h, args); !result.IsError {
			t.Errorf("%s went through", handler)
		}
	}

	bot.err = errors.New("Bad Request: not enough rights")
	for _, h := range []func(context.Context, mcpRequest) (*mcpResult, error){
		r.botPinMessage, r.botUnpinMessage, r.botEditMessage, r.botSendMessage,
	} {
		if result, _ := call(t, h, map[string]any{"chat_id": "424242", "message_id": float64(9), "text": "x"}); !result.IsError {
			t.Error("a refusal from Telegram was taken for success")
		}
	}
}
