package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// A client that follows the schema to the letter has to be told the records are objects,
// or it sends strings.
func TestArraysSayWhatTheyHold(t *testing.T) {
	opts := feedOptions(t)
	opts.AllowWrite = true
	srv := server.NewMCPServer("mcp-telegram", "test", server.WithToolCapabilities(true))
	if err := Register(srv, opts); err != nil {
		t.Fatal(err)
	}
	tools := srv.ListTools()

	items := tools["telegram_notes_append"].Tool.InputSchema.Properties["items"].(map[string]any)
	if schema, ok := items["items"].(map[string]any); !ok || schema["type"] != "object" {
		t.Errorf("notes items are %v", items)
	}
	files := tools["telegram_bot_send_album"].Tool.InputSchema.Properties["files"].(map[string]any)
	if schema, ok := files["items"].(map[string]any); !ok || schema["type"] != "object" {
		t.Errorf("album files are %v", files)
	}
	filter := tools["telegram_notes_read"].Tool.InputSchema.Properties["filter"].(map[string]any)
	if filter["type"] != "object" || filter["additionalProperties"] != true {
		t.Errorf("the notes filter is %v", filter)
	}
}

// max_bytes asks a batch to fit in less, for a client that cuts tool output short: the whole
// answer, sent once, as text only.
func TestMaxBytes(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}
	userOf(opts).messages = sampleMessages(200)

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "small", "chat_id": "-1001111111111", "start_min_id": float64(1)}); result.IsError {
		t.Fatal(text)
	}
	result, text := call(t, r.feedRead, map[string]any{"feed": "small", "limit": float64(200), "max_bytes": float64(4096)})
	if result.IsError || len(text) > 4096 || len(text) < 3000 || !strings.Contains(text, `"has_more":true`) {
		t.Errorf("a 4 KB batch is %d bytes", len(text))
	}
	if len(result.Content) != 1 || result.StructuredContent != nil {
		t.Errorf("the answer is sent %d times and structured too: %v", len(result.Content), result.StructuredContent != nil)
	}
	for _, bad := range []float64{100, 50000} {
		if result, _ := call(t, r.feedRead, map[string]any{"feed": "small", "max_bytes": bad}); !result.IsError {
			t.Errorf("max_bytes %v was taken", bad)
		}
	}

	// A read of the latest keeps the newest messages and says where to go further back.
	result, text = call(t, r.userHistory, map[string]any{"chat_id": "-1001111111111", "format": "compact", "max_bytes": float64(2048)})
	if result.IsError || !strings.Contains(text, `"trimmed":true`) || !strings.Contains(text, `"i":352509`) ||
		strings.Contains(text, `"i":352311,`) || !strings.Contains(text, `"next_offset_id"`) || len(text) > 2048 {
		t.Errorf("a trimmed latest read: %s", text[:min(len(text), 300)])
	}

	// A read forward keeps the first and goes on from the last one kept.
	result, text = call(t, r.userHistory, map[string]any{"chat_id": "-1001111111111", "min_id": float64(1),
		"limit": float64(200), "format": "full", "max_bytes": float64(2048)})
	if result.IsError || !strings.Contains(text, `"trimmed":true`) || !strings.Contains(text, `"has_more":true`) ||
		!strings.Contains(text, `"id":352310`) || len(text) > 2048 {
		t.Errorf("a trimmed forward read: %s", text[:min(len(text), 300)])
	}

	// Full without max_bytes is not cut.
	if _, text := call(t, r.userHistory, map[string]any{"chat_id": "-1001111111111"}); strings.Contains(text, `"trimmed"`) {
		t.Error("a full read without max_bytes was cut")
	}

	// A search keeps the first matches.
	result, text = call(t, r.userSearch, map[string]any{"chat_id": "-1001111111111", "query": "x", "max_bytes": float64(2048)})
	if result.IsError || !strings.Contains(text, `"trimmed":true`) || strings.Contains(text, `"link_base"`) || len(text) > 2048 {
		t.Errorf("a trimmed full search: %s", text[:min(len(text), 300)])
	}
	if result, _ := call(t, r.userSearch, map[string]any{"chat_id": "-1001111111111", "query": "x", "max_bytes": float64(1)}); !result.IsError {
		t.Error("a bad max_bytes was taken by search")
	}
	if result, _ := call(t, r.userHistory, map[string]any{"chat_id": "-1001111111111", "max_bytes": float64(1)}); !result.IsError {
		t.Error("a bad max_bytes was taken by history")
	}
}

// A PDF answers with its text first, and the file only when it is small enough to embed.
func TestPDFAnswers(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	userOf(opts).media = telegram.MediaContent{Kind: telegram.MediaPDF, MimeType: "application/pdf", Data: []byte("%PDF"),
		Text: "Izvod računa", TextNote: "text extracted, 1 pages", Pages: 1}
	result, _ := call(t, r.userMedia, map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)})
	if text := result.Content[1].(mcp.TextContent).Text; !strings.Contains(text, "text extracted, 1 pages") || !strings.Contains(text, "Izvod računa") {
		t.Errorf("the text block is %q", text)
	}
	if _, ok := result.Content[2].(mcp.EmbeddedResource); !ok {
		t.Errorf("a small PDF is not embedded: %T", result.Content[2])
	}

	userOf(opts).media = telegram.MediaContent{Kind: telegram.MediaPDF, MimeType: "application/pdf",
		Data: make([]byte, telegram.MediaEmbedBytes+1), TextNote: "no extractable text in 3 pages"}
	result, _ = call(t, r.userMedia, map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)})
	if len(result.Content) != 3 || !strings.Contains(result.Content[2].(mcp.TextContent).Text, "more than the 10 MB") {
		t.Errorf("a large PDF answered %+v", result.Content[2])
	}
}

// panicking stands in for an account whose media read panics.
type panicking struct{ *fakeUser }

func (panicking) Media(context.Context, int64, int) (telegram.MediaContent, error) { panic("boom") }

// No failure answers with nothing: a panic and an empty error both become words.
func TestMediaNeverAnswersWithNothing(t *testing.T) {
	opts := testOptions(t, testLists())
	accounts := opts.Accounts.(fakeAccounts)
	user := accounts[mainAccount]
	r := &registry{opts: opts}

	user.err = errors.New("")
	if result, _ := call(t, r.userMedia, map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)}); !result.IsError ||
		!strings.Contains(textOf(t, result), "no reason") {
		t.Errorf("an empty error: %s", textOf(t, result))
	}
	if toolError(nil).Content[0].(mcp.TextContent).Text == "" {
		t.Error("a nil error answered with nothing")
	}

	r.opts.Accounts = panickingAccounts{panicking{user}}
	if result, _ := call(t, r.userMedia, map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)}); !result.IsError ||
		!strings.Contains(textOf(t, result), "unexpectedly") {
		t.Errorf("a panic: %s", textOf(t, result))
	}

	// A caller that gave up is told so.
	r.opts.Accounts = accounts
	user.err = context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, _ := r.userMedia(ctx, request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)}))
	if !result.IsError || !strings.Contains(textOf(t, result), "longer than") {
		t.Errorf("a timeout: %s", textOf(t, result))
	}
}

type panickingAccounts struct{ user panicking }

func (p panickingAccounts) Names() []string { return []string{mainAccount} }

func (p panickingAccounts) Account(string) (string, Account, bool) { return mainAccount, p.user, true }

func TestJSONResultAndRoom(t *testing.T) {
	result, err := jsonResult(map[string]int{"a": 1})
	if err != nil || len(result.Content) != 1 || result.StructuredContent != nil || textOf(t, result) != `{"a":1}` {
		t.Errorf("a JSON answer is %+v", result)
	}
	if result, _ := jsonResult(make(chan int)); !result.IsError || !strings.Contains(textOf(t, result), "encode") {
		t.Error("an answer that cannot be encoded did not say so")
	}

	if room(0, struct{}{}) != 0 {
		t.Error("no cap became a cap")
	}
	if got := room(1024, map[string]string{"t": strings.Repeat("x", 2000)}); got != 1 {
		t.Errorf("an envelope past the cap leaves %d bytes", got)
	}
	if got := room(1024, make(chan int)); got != 1024 {
		t.Errorf("an envelope that cannot be encoded leaves %d bytes", got)
	}
	if got := room(4096, struct{}{}); got != 4096-2-envelopeSlack {
		t.Errorf("an empty envelope leaves %d bytes", got)
	}
}
