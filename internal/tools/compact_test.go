package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// sampleMessages is a stretch of a forum topic as it reads: people asking and answering,
// now and then a screenshot or a PDF, links behind words, the odd service message.
func sampleMessages(count int) []telegram.Message {
	start := time.Date(2026, 10, 31, 8, 0, 0, 0, time.UTC)
	messages := make([]telegram.Message, 0, count)
	for i := 0; i < count; i++ {
		id := 352310 + i
		message := telegram.Message{
			ID: id, ChatID: -1001234567891, Date: start.Add(time.Duration(i) * 7 * time.Minute),
			Author:   telegram.Author{ID: int64(1000 + i%7), Kind: "user", Name: fmt.Sprintf("Участник номер %d из чата", i%7), Username: "member"},
			Text:     strings.Repeat("Подскажите, кто открывал счёт в Raiffeisen с ВНЖ по работе? ", 2),
			ThreadID: 8,
			Link:     fmt.Sprintf("https://t.me/example_forum/%d?thread=8", id),
		}
		if i%4 == 1 {
			message.ReplyToMessageID = id - 1
		}
		if i%10 == 3 {
			message.Attachments = []telegram.Attachment{{Kind: telegram.KindPhoto, Width: 1280, Height: 960, Size: 120000, FileID: "123"}}
		}
		if i%25 == 7 {
			message.Attachments = []telegram.Attachment{{Kind: telegram.KindDocument, FileName: "spisak.pdf", MimeType: "application/pdf", Size: 1300000}}
			message.Links = []telegram.Link{{Text: "форма", URL: "https://www.raiffeisenbank.rs/forma"}}
		}
		if i == 0 {
			message = telegram.Message{ID: id, ChatID: message.ChatID, Date: message.Date, Service: "topic_create", ThreadID: 8,
				Link: message.Link}
		}
		messages = append(messages, message)
	}
	return messages
}

func TestTheCompactShape(t *testing.T) {
	messages := sampleMessages(10)

	service := compact(messages[0], 8)
	if raw, _ := json.Marshal(service); string(raw) != `{"i":352310,"d":"10-31T08:00","s":"topic_create"}` {
		t.Errorf("a service message is %s", raw)
	}

	reply := compact(messages[1], 8)
	if reply.R != 352310 || reply.Th != 0 || reply.A != "Участник номер 1 из чата" || reply.D != "10-31T08:07" {
		t.Errorf("a reply is %+v", reply)
	}
	if other := compact(messages[1], 0); other.Th != 8 {
		t.Errorf("a message of another thread says thread %d", other.Th)
	}

	photo := compact(messages[3], 8)
	if len(photo.Att) != 1 || photo.Att[0] != "photo 1280x960" {
		t.Errorf("a photo is %v", photo.Att)
	}
	pdf := compact(messages[7], 8)
	if len(pdf.Att) != 1 || pdf.Att[0] != "doc spisak.pdf 1.2MB" || len(pdf.U) != 1 {
		t.Errorf("a PDF is %v, links %v", pdf.Att, pdf.U)
	}

	long := telegram.Message{ID: 1, Author: telegram.Author{Name: strings.Repeat("я", 40)}}
	if name := []rune(compact(long, 0).A); len(name) != authorWidth || name[authorWidth-1] != '…' {
		t.Errorf("a long name is %q", string(name))
	}

	raw, _ := json.Marshal(reply)
	for _, gone := range []string{"username", "link", "chat_id", "edited", `"1001"`} {
		if strings.Contains(string(raw), gone) {
			t.Errorf("the compact shape carries %s: %s", gone, raw)
		}
	}

	for attachment, want := range map[telegram.Attachment]string{
		{Kind: telegram.KindVoice, Duration: 7}:                                            "voice 7s",
		{Kind: telegram.KindVideo, Width: 1920, Height: 1080, Duration: 12, Size: 5 << 20}: "video 1920x1080 12s 5.0MB",
		{Kind: telegram.KindDocument, FileName: "a.txt", Size: 2048}:                       "doc a.txt 2KB",
		{Kind: telegram.KindDocument, Size: 100}:                                           "doc 100B",
	} {
		if got := compactAttachment(attachment); got != want {
			t.Errorf("%+v is %q, want %q", attachment, got, want)
		}
	}
}

func TestLinkBase(t *testing.T) {
	if base, thread := linkBase(sampleMessages(2)); base != "https://t.me/example_forum/" || thread != 8 {
		t.Errorf("linkBase = (%q, %d)", base, thread)
	}
	if base, thread := linkBase([]telegram.Message{{Link: "https://t.me/c/1234567890/33422"}}); base != "https://t.me/c/1234567890/" || thread != 0 {
		t.Errorf("a private chat: (%q, %d)", base, thread)
	}
	if base, _ := linkBase([]telegram.Message{{ID: 1}, {Link: "nolink"}}); base != "" {
		t.Errorf("no links: %q", base)
	}
}

// A reply whose question came in an earlier batch carries the question's start; one whose
// question is in the batch does not, and nothing is looked up for it.
func TestRepliesQuoteWhatCameBefore(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}
	user := userOf(opts)
	user.topicTitle = "ВНЖ и банки"
	user.messages = []telegram.Message{
		{ID: 100, Text: "a reply to an old one", ReplyToMessageID: 40},
		{ID: 101, Text: "a reply in the batch", ReplyToMessageID: 100},
		{ID: 102, Text: "another reply to the old one", ReplyToMessageID: 40},
		{ID: 103, Text: "a reply to a picture", ReplyToMessageID: 41},
		{ID: 104, Text: "a reply to a topic", ReplyToMessageID: 42},
		{ID: 105, Text: "a reply to one that is gone", ReplyToMessageID: 43},
	}
	user.earlier = []telegram.Message{
		{ID: 40, Text: strings.Repeat("д", 200)},
		{ID: 41, Attachments: []telegram.Attachment{{Kind: telegram.KindPhoto, Width: 10, Height: 10}}},
		{ID: 42, Service: "topic_create"},
	}

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "q", "chat_id": "-1001111111111", "start_min_id": float64(1), "thread_id": float64(8)}); result.IsError ||
		!strings.Contains(text, `"chat_title":"accounting"`) || !strings.Contains(text, `"thread_title":"ВНЖ и банки"`) {
		t.Fatalf("create: %s", text)
	}

	result, _ := call(t, r.feedRead, map[string]any{"feed": "q"})
	var payload struct {
		ChatTitle   string           `json:"chat_title"`
		ThreadTitle string           `json:"thread_title"`
		Messages    []compactMessage `json:"messages"`
	}
	payloadOf(t, result, &payload)

	quote := []rune(payload.Messages[0].Rq)
	if len(quote) != quoteLength || quote[len(quote)-1] != '…' {
		t.Errorf("a long question is quoted as %d characters", len(quote))
	}
	if payload.Messages[1].Rq != "" {
		t.Error("a question in the batch was quoted")
	}
	if payload.Messages[2].Rq == "" || payload.Messages[3].Rq != "[photo 10x10]" || payload.Messages[4].Rq != "[topic_create]" ||
		payload.Messages[5].Rq != "" {
		t.Errorf("the quotes are %+v", payload.Messages)
	}
	if len(user.lookedUp) != 1 || len(user.lookedUp[0]) != 4 {
		t.Errorf("the lookups were %v", user.lookedUp)
	}
	if payload.ChatTitle != "accounting" || payload.ThreadTitle != "ВНЖ и банки" {
		t.Errorf("the titles are %q / %q", payload.ChatTitle, payload.ThreadTitle)
	}

	_, list := call(t, r.feedList, nil)
	if !strings.Contains(list, `"chat_title":"accounting"`) {
		t.Errorf("the list: %s", list)
	}

	// A failed lookup costs only the quotes.
	user.earlierErr = errors.New("no connection")
	if result, text := call(t, r.feedRead, map[string]any{"feed": "q"}); result.IsError || strings.Contains(text, `"rq"`) {
		t.Errorf("a failed lookup: %s", text)
	}

	// No more than maxQuotes are looked up in one batch.
	many := make([]telegram.Message, 0, maxQuotes+10)
	for i := 0; i < maxQuotes+10; i++ {
		many = append(many, telegram.Message{ID: 1000 + i, ReplyToMessageID: 1 + i})
	}
	user.earlierErr, user.lookedUp = nil, nil
	_ = quotes(context.Background(), user, 1, many)
	if len(user.lookedUp) != 1 || len(user.lookedUp[0]) != maxQuotes {
		t.Errorf("a batch of many replies looked up %v", len(user.lookedUp[0]))
	}
	if quotes(context.Background(), user, 1, []telegram.Message{{ID: 1}}) != nil {
		t.Error("a batch without replies looked something up")
	}
}

// How big a batch of a hundred messages is in each shape, for the record.
func TestCompactIsSmaller(t *testing.T) {
	messages := sampleMessages(100)
	full, _ := json.Marshal(messages)
	shape, _ := shaped(messages, formatCompact, 8, 0, nil)
	small, _ := json.Marshal(shape)
	t.Logf("100 messages: full %d bytes, compact %d bytes", len(full), len(small))
	// The text is the bulk of both and is kept whole; the rest shrinks.
	if len(small)*4 > len(full)*3 {
		t.Errorf("compact is %d bytes against %d full", len(small), len(full))
	}

	// Without the text, what is left of a message is what the compact shape saves on.
	for i := range messages {
		messages[i].Text = ""
	}
	full, _ = json.Marshal(messages)
	shape, _ = shaped(messages, formatCompact, 8, 0, nil)
	small, _ = json.Marshal(shape)
	t.Logf("100 messages without text: full %d bytes, compact %d bytes", len(full), len(small))
	if len(small)*2 > len(full) {
		t.Errorf("without text compact is %d bytes against %d full", len(small), len(full))
	}
}

// A feed batch never grows past the cap, whatever its limit: what does not fit is left for
// the next read, and cannot be acknowledged before it is read.
func TestAFeedBatchStopsBeforeTheCap(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}
	user := userOf(opts)
	user.messages = sampleMessages(500)

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "big", "chat_id": "-1001111111111", "start_min_id": float64(1)}); result.IsError {
		t.Fatal(text)
	}

	result, text := call(t, r.feedRead, map[string]any{"feed": "big", "limit": float64(500), "holder": "h"})
	if result.IsError {
		t.Fatal(text)
	}
	if len(text) > maxBatchBytes+2048 {
		t.Errorf("the batch is %d bytes", len(text))
	}
	var payload struct {
		Count      int    `json:"count"`
		HasMore    bool   `json:"has_more"`
		LastID     int    `json:"last_id"`
		Format     string `json:"format"`
		LinkBase   string `json:"link_base"`
		LinkThread int    `json:"link_thread"`
		Messages   []map[string]any
	}
	payloadOf(t, result, &payload)
	if payload.Format != "compact" || payload.Count >= 500 || !payload.HasMore || payload.Count != len(payload.Messages) {
		t.Fatalf("the batch: count %d, more %v, format %s", payload.Count, payload.HasMore, payload.Format)
	}
	if payload.LastID != 352310+payload.Count-1 || payload.LinkBase != "https://t.me/example_forum/" || payload.LinkThread != 8 {
		t.Errorf("last_id %d, link_base %q, link_thread %d", payload.LastID, payload.LinkBase, payload.LinkThread)
	}
	if result, _ := call(t, r.feedAck, map[string]any{"feed": "big", "up_to_id": float64(payload.LastID + 1), "holder": "h"}); !result.IsError {
		t.Error("a message past the batch was acknowledged")
	}

	// The full shape is capped as well.
	if result, _ := call(t, r.feedRelease, map[string]any{"feed": "big", "holder": "h"}); result.IsError {
		t.Fatal("release failed")
	}
	result, text = call(t, r.feedRead, map[string]any{"feed": "big", "limit": float64(500), "format": "full"})
	if result.IsError || len(text) > maxBatchBytes+4096 || !strings.Contains(text, `"format":"full"`) ||
		!strings.Contains(text, `"has_more":true`) {
		t.Errorf("a full batch is %d bytes", len(text))
	}

	if result, _ := call(t, r.feedRead, map[string]any{"feed": "big", "format": "tiny"}); !result.IsError {
		t.Error("an unknown format was taken")
	}
}

func TestCompactHistoryAndSearch(t *testing.T) {
	opts := testOptions(t, testLists())
	r := &registry{opts: opts}
	userOf(opts).messages = sampleMessages(5)

	result, err := r.userHistory(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111", "thread_id": float64(8), "format": "compact",
	}))
	if err != nil || result.IsError {
		t.Fatal(err)
	}
	text := textOf(t, result)
	if !strings.Contains(text, `"link_base":"https://t.me/example_forum/"`) || !strings.Contains(text, `"i":352311`) ||
		strings.Contains(text, `"author"`) {
		t.Errorf("a compact history: %s", text)
	}

	result, _ = r.userSearch(context.Background(), request(map[string]any{
		"chat_id": "-1001111111111", "query": "Raiffeisen", "format": "compact",
	}))
	if text := textOf(t, result); result.IsError || !strings.Contains(text, `"t":"Подскажите`) || strings.Contains(text, `"author"`) {
		t.Errorf("a compact search: %s", text)
	}

	// Full stays the default for both.
	result, _ = r.userHistory(context.Background(), request(map[string]any{"chat_id": "-1001111111111"}))
	if !strings.Contains(textOf(t, result), `"author"`) {
		t.Error("history is not full by default")
	}
	for _, handler := range []func(context.Context, mcpRequest) (*mcpResult, error){r.userHistory, r.userSearch} {
		if result, _ := handler(context.Background(), request(map[string]any{"chat_id": "-1001111111111", "query": "x", "format": "tiny"})); !result.IsError {
			t.Error("an unknown format was taken")
		}
	}
}
