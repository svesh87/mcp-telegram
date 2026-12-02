package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// rawSample is a message as the account hands it over raw.
func rawSample() map[string]any {
	return map[string]any{
		"@type": "message",
		"ID":    736263,
		"RichMessage": map[string]any{
			"@type":  "richMessage",
			"Blocks": []any{map[string]any{"@type": "pageBlockParagraph", "Text": map[string]any{"@type": "textPlain", "Text": "Начисления"}}},
		},
	}
}

type rawPayload struct {
	ChatID       int64           `json:"chat_id"`
	MessageID    int             `json:"message_id"`
	Bytes        int             `json:"bytes"`
	Truncated    bool            `json:"truncated"`
	Message      json.RawMessage `json:"message"`
	MessageStart string          `json:"message_start"`
}

// The raw tool answers with the message as it came, under the envelope every tool uses.
func TestRawAnswersWithTheMessage(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}
	userOf(opts).raw = rawSample()

	result, err := r.userRaw(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(736263)}))
	if err != nil {
		t.Fatal(err)
	}
	var payload rawPayload
	payloadOf(t, result, &payload)

	if payload.ChatID != readableChat || payload.MessageID != 736263 || payload.Truncated || payload.MessageStart != "" {
		t.Errorf("the envelope is %+v", payload)
	}
	want := `{"@type":"message","ID":736263,"RichMessage":{"@type":"richMessage","Blocks":[{"@type":"pageBlockParagraph","Text":{"@type":"textPlain","Text":"Начисления"}}]}}`
	if string(payload.Message) != want || payload.Bytes != len(want) {
		t.Errorf("the message is %s (%d bytes)", payload.Message, payload.Bytes)
	}
	if userOf(opts).rawOf != 736263 {
		t.Errorf("message %d was read", userOf(opts).rawOf)
	}

	// The message can come from a link.
	if result, _ := r.userRaw(context.Background(), request(map[string]any{"chat_id": "https://t.me/accounting/8/77"})); result.IsError ||
		userOf(opts).rawOf != 77 {
		t.Errorf("a link to the message read message %d", userOf(opts).rawOf)
	}
}

// Raw is a way to read, so it is held to the reading rules: a chat the account may not
// read is refused before anything is asked of Telegram.
func TestRawIsHeldToTheReadingRules(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}
	userOf(opts).raw = rawSample()

	result, err := r.userRaw(context.Background(), request(map[string]any{"chat_id": "-1003333333333", "message_id": float64(5)}))
	if err != nil || !result.IsError || !strings.Contains(textOf(t, result), "not allowed") {
		t.Errorf("a chat nobody allowed: %v, %s", err, textOf(t, result))
	}
	if userOf(opts).rawOf != 0 {
		t.Error("a chat nobody allowed was read all the same")
	}

	// The same chat and message the history may read, raw may read.
	if result, _ := r.userRaw(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)})); result.IsError {
		t.Errorf("a readable chat was refused: %s", textOf(t, result))
	}

	refusals := []struct {
		name      string
		arguments map[string]any
		want      string
	}{
		{"no message", map[string]any{"chat_id": "-1001111111111"}, "message_id is required: the message to show"},
		{"no account", map[string]any{"account": "", "chat_id": "-1001111111111", "message_id": float64(5)}, "account is required"},
		{"a chat that is not one", map[string]any{"chat_id": "accounting", "message_id": float64(5)}, "neither a chat identifier nor a t.me link"},
		{"a cap out of range", map[string]any{"chat_id": "-1001111111111", "message_id": float64(5), "max_bytes": float64(10)}, "max_bytes must be between"},
	}
	for _, c := range refusals {
		result, _ := r.userRaw(context.Background(), request(c.arguments))
		if !result.IsError || !strings.Contains(textOf(t, result), c.want) {
			t.Errorf("%s: %s", c.name, textOf(t, result))
		}
	}

	// What Telegram says about a message that is not there comes back in words.
	userOf(opts).err = errors.New("message 5 is not in chat -1001111111111: it was deleted, or there never was one")
	result, _ = r.userRaw(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)}))
	if !result.IsError || !strings.Contains(textOf(t, result), "is not in chat") {
		t.Errorf("a missing message: %s", textOf(t, result))
	}

	// A value that cannot be written as JSON is an error, not an empty answer.
	userOf(opts).err, userOf(opts).raw = nil, map[string]any{"bad": make(chan int)}
	if result, _ := r.userRaw(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)})); !result.IsError {
		t.Error("a message that does not encode was answered")
	}
}

// A message bigger than the cap comes as the start of its JSON, and the answer says so
// and stays under the cap.
func TestRawIsCutToTheCap(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}

	blocks := make([]any, 0, 400)
	for i := 0; i < 400; i++ {
		blocks = append(blocks, map[string]any{"@type": "pageBlockParagraph", "Text": "строка «с кавычками» " + strings.Repeat("я", 40)})
	}
	userOf(opts).raw = map[string]any{"@type": "message", "Blocks": blocks}

	for _, limit := range []int{1024, 4096, 40960} {
		result, err := r.userRaw(context.Background(), request(map[string]any{
			"chat_id": "-1001111111111", "message_id": float64(5), "max_bytes": float64(limit),
		}))
		if err != nil {
			t.Fatal(err)
		}
		text := textOf(t, result)
		if len(text) > limit {
			t.Errorf("an answer capped at %d is %d bytes", limit, len(text))
		}

		var payload rawPayload
		payloadOf(t, result, &payload)
		if !payload.Truncated || len(payload.Message) != 0 || payload.Bytes < 40960 {
			t.Errorf("at %d the envelope is truncated=%v, %d bytes", limit, payload.Truncated, payload.Bytes)
		}
		if !strings.HasPrefix(payload.MessageStart, `{"@type":"message","Blocks":[{"@type":"pageBlockParagraph"`) ||
			len(payload.MessageStart) < limit/4 {
			t.Errorf("at %d the start is %d bytes: %.80s", limit, len(payload.MessageStart), payload.MessageStart)
		}
	}

	// Without a cap of its own the answer takes the default one.
	result, _ := r.userRaw(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "message_id": float64(5)}))
	if text := textOf(t, result); len(text) > maxBatchBytes || !strings.Contains(text, `"truncated":true`) {
		t.Errorf("the default cap gave %d bytes", len(text))
	}

	if startOf("text", 0) != "" || startOf("", 10) != "" {
		t.Error("a cut with no room is something")
	}
}

// The tool is offered on a read-only server and says it only reads, which is what lets a
// client call it without asking whether it may write.
func TestRawIsAReadingTool(t *testing.T) {
	srv := server.NewMCPServer("mcp-telegram", "test", server.WithToolCapabilities(true))
	if err := Register(srv, testOptions(t, testLists())); err != nil {
		t.Fatal(err)
	}

	tool, ok := srv.ListTools()["telegram_user_raw"]
	if !ok {
		t.Fatal("the raw tool is not registered on a read-only server")
	}
	if hint := tool.Tool.Annotations.ReadOnlyHint; hint == nil || !*hint {
		t.Error("the raw tool does not say it only reads")
	}
	if !contains(tool.Tool.InputSchema.Required, "chat_id") {
		t.Errorf("the raw tool requires %v", tool.Tool.InputSchema.Required)
	}
}

// Why something was not read travels in both shapes: "not_read_reason" in the full one,
// "nr" in the compact one, next to the text a rich message was flattened into.
func TestTheReasonTravelsInBothShapes(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}
	userOf(opts).messages = []telegram.Message{
		{ID: 1, ChatID: readableChat, Author: telegram.Author{Name: "Anna"}, Text: "1. Налог с оборота\n2. Подоходный",
			NotReadReason: "rich message content left out of the text: pageBlockMap"},
		{ID: 2, ChatID: readableChat, Author: telegram.Author{Name: "Anna"},
			NotReadReason: "nothing readable in this message: constructor message, no optional fields set"},
		{ID: 3, ChatID: readableChat, Author: telegram.Author{Name: "Anna"}, Text: "обычное"},
	}

	short := compact(userOf(opts).messages[0], 0)
	if short.T != "1. Налог с оборота\n2. Подоходный" || short.Nr != "rich message content left out of the text: pageBlockMap" {
		t.Errorf("the compact message is %+v", short)
	}
	if raw, _ := json.Marshal(compact(userOf(opts).messages[2], 0)); strings.Contains(string(raw), `"nr"`) {
		t.Errorf("a message read whole carries a note: %s", raw)
	}

	for format, key := range map[string]string{"compact": `"nr":`, "full": `"not_read_reason":`} {
		result, err := r.userHistory(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "format": format}))
		if err != nil || result.IsError {
			t.Fatalf("%s: %v", format, err)
		}
		text := textOf(t, result)
		if strings.Count(text, key) != 2 || !strings.Contains(text, "pageBlockMap") || !strings.Contains(text, "nothing readable") ||
			!strings.Contains(text, `1. Налог с оборота\n2. Подоходный`) {
			t.Errorf("the %s history is %s", format, text)
		}
	}
}
