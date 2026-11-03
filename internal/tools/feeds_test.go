package tools

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/notes"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

func feedOptions(t *testing.T) Options {
	t.Helper()
	opts := testOptions(t, testLists())
	store, err := feeds.Open(filepath.Join(t.TempDir(), feeds.FileName))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := notes.Open(filepath.Join(t.TempDir(), notes.Dir))
	if err != nil {
		t.Fatal(err)
	}
	opts.Feeds, opts.Notes = store, journal
	return opts
}

type (
	mcpRequest = mcp.CallToolRequest
	mcpResult  = mcp.CallToolResult
)

func call(t *testing.T, handler func(context.Context, mcpRequest) (*mcpResult, error), args map[string]any) (*mcpResult, string) {
	t.Helper()
	result, err := handler(context.Background(), request(args))
	if err != nil {
		t.Fatal(err)
	}
	return result, textOf(t, result)
}

func TestFeedToolsAreRegistered(t *testing.T) {
	names := registeredTools(t, feedOptions(t))
	for _, want := range []string{"telegram_feed_create", "telegram_feed_list", "telegram_feed_read", "telegram_feed_ack",
		"telegram_feed_release", "telegram_notes_read", "telegram_notes_collections"} {
		if !contains(names, want) {
			t.Errorf("%s is missing", want)
		}
	}
	for _, writing := range []string{"telegram_feed_delete", "telegram_notes_append"} {
		if contains(names, writing) {
			t.Errorf("%s is registered without --allow-write", writing)
		}
	}

	opts := feedOptions(t)
	opts.AllowWrite = true
	names = registeredTools(t, opts)
	if !contains(names, "telegram_feed_delete") || !contains(names, "telegram_notes_append") {
		t.Error("the writing feed tools are missing with --allow-write")
	}

	if contains(registeredTools(t, testOptions(t, testLists())), "telegram_feed_read") {
		t.Error("feed tools are registered without a store")
	}
}

// The round a scheduled reader makes: create, read (the cursor stays), acknowledge (it
// moves), read on from there.
func TestFeedRound(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}
	user := userOf(opts)
	user.messages = []telegram.Message{{ID: 10, Date: time.Unix(100, 0)}, {ID: 11, Date: time.Unix(200, 0)}}
	user.more = true

	result, text := call(t, r.feedCreate, map[string]any{
		"feed": "srb-cases", "chat_id": "https://t.me/accounting/8", "start": "2026-10-31",
	})
	if result.IsError || !strings.Contains(text, `"created":true`) || !strings.Contains(text, `"thread_id":8`) ||
		!strings.Contains(text, `"account":"global"`) {
		t.Fatalf("create: %s", text)
	}
	if result, text := call(t, r.feedCreate, map[string]any{
		"feed": "srb-cases", "chat_id": "https://t.me/accounting/8", "start": "2026-10-31",
	}); result.IsError || !strings.Contains(text, `"created":false`) {
		t.Errorf("the same feed again: %s", text)
	}

	result, text = call(t, r.feedRead, map[string]any{"feed": "srb-cases", "limit": float64(2), "holder": "digest"})
	if result.IsError || !strings.Contains(text, `"last_id":11`) || !strings.Contains(text, `"has_more":true`) ||
		!strings.Contains(text, `"cursor_id":0`) {
		t.Fatalf("read: %s", text)
	}
	if got := user.historyOpts; got.ThreadID != 8 || got.Since.IsZero() || got.MinID != 0 || got.Limit != 2 {
		t.Errorf("the first read asked for %+v", got)
	}

	// Another run is told the feed is busy.
	if result, text := call(t, r.feedRead, map[string]any{"feed": "srb-cases", "holder": "other"}); !result.IsError ||
		!strings.Contains(text, "busy until") {
		t.Errorf("a second run: %s", text)
	}

	if result, text := call(t, r.feedAck, map[string]any{"feed": "srb-cases", "up_to_id": float64(11), "holder": "digest"}); result.IsError ||
		!strings.Contains(text, `"cursor_id":11`) {
		t.Fatalf("ack: %s", text)
	}

	user.more = false
	if result, _ := call(t, r.feedRead, map[string]any{"feed": "srb-cases", "holder": "other"}); result.IsError {
		t.Fatal("the next run could not read")
	}
	if got := user.historyOpts; got.MinID != 11 || !got.Since.IsZero() {
		t.Errorf("the second read asked for %+v", got)
	}

	_, text = call(t, r.feedList, nil)
	// Read to the end but not acknowledged yet: not caught up.
	if !strings.Contains(text, `"caught_up":false`) || !strings.Contains(text, `"lease_holder":"other"`) ||
		strings.Contains(text, `"served`) {
		t.Errorf("list: %s", text)
	}

	if result, _ := call(t, r.feedRelease, map[string]any{"feed": "srb-cases", "holder": "other"}); result.IsError {
		t.Error("release failed")
	}
	if result, _ := call(t, r.feedDelete, map[string]any{"feed": "srb-cases"}); result.IsError {
		t.Error("delete failed")
	}
	if result, _ := call(t, r.feedDelete, map[string]any{"feed": "srb-cases"}); !result.IsError {
		t.Error("a feed was deleted twice")
	}
}

func TestFeedRefusals(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}

	for name, args := range map[string]map[string]any{
		"a chat nobody allowed": {"feed": "x", "chat_id": "-1003333333333", "start_min_id": float64(1)},
		"a bad start":           {"feed": "x", "chat_id": "-1001111111111", "start": "yesterday"},
		"no start":              {"feed": "x", "chat_id": "-1001111111111"},
		"a bad thread":          {"feed": "x", "chat_id": "-1001111111111", "start_min_id": float64(1), "thread_id": float64(-1)},
		"no name":               {"chat_id": "-1001111111111", "start_min_id": float64(1)},
	} {
		if result, _ := call(t, r.feedCreate, args); !result.IsError {
			t.Errorf("%s: created", name)
		}
	}

	if result, _ := call(t, r.feedCreate, map[string]any{"feed": "acc", "chat_id": "-1001111111111", "start_min_id": float64(5)}); result.IsError {
		t.Fatal("create failed")
	}

	refusals := map[string]map[string]any{
		"no feed":      {},
		"unknown feed": {"feed": "nothing"},
		"a bad limit":  {"feed": "acc", "limit": float64(501)},
	}
	for name, args := range refusals {
		if result, _ := call(t, r.feedRead, args); !result.IsError {
			t.Errorf("read %s: answered", name)
		}
	}

	// Access taken away since the feed was made is refused on the next read.
	if _, err := opts.Rules.Set(access.AccountOwner(mainAccount), readableChat, access.None, ""); err != nil {
		t.Fatal(err)
	}
	if result, text := call(t, r.feedRead, map[string]any{"feed": "acc"}); !result.IsError || !strings.Contains(text, "not allowed") {
		t.Errorf("a read after access was taken away: %s", text)
	}
	if _, err := opts.Rules.Set(access.AccountOwner(mainAccount), readableChat, access.Read, ""); err != nil {
		t.Fatal(err)
	}

	// A failed read releases the lease, so the next run is not kept off for nothing.
	userOf(opts).err = errors.New("no connection")
	if result, _ := call(t, r.feedRead, map[string]any{"feed": "acc", "holder": "a"}); !result.IsError {
		t.Error("a failed read answered")
	}
	if feed, _ := opts.Feeds.Get("acc"); feed.Holder != "" {
		t.Errorf("a failed read kept the lease of %q", feed.Holder)
	}

	// A read cut short still holds what it got.
	userOf(opts).err = &telegram.Incomplete{Reason: "Telegram asks to wait 300 s", NextMinID: 6}
	userOf(opts).messages = []telegram.Message{{ID: 6}}
	if result, text := call(t, r.feedRead, map[string]any{"feed": "acc", "holder": "a"}); result.IsError ||
		!strings.Contains(text, `"incomplete":true`) || !strings.Contains(text, `"last_id":6`) {
		t.Errorf("an incomplete read: %s", text)
	}
	userOf(opts).err = nil

	// The feed's account gone from the server.
	if _, _, err := opts.Feeds.Create(feeds.Spec{Name: "orphan", Account: "gone", ChatID: readableChat, StartMinID: 1}); err != nil {
		t.Fatal(err)
	}
	if result, text := call(t, r.feedRead, map[string]any{"feed": "orphan"}); !result.IsError || !strings.Contains(text, "not on this server") {
		t.Errorf("an orphaned feed: %s", text)
	}

	for name, args := range map[string]map[string]any{
		"ack without a feed":      {"up_to_id": float64(1)},
		"ack without an id":       {"feed": "acc"},
		"ack by another holder":   {"feed": "acc", "up_to_id": float64(6), "holder": "b"},
		"release without a feed":  {},
		"release another's lease": {"feed": "acc", "holder": "b"},
	} {
		handler := r.feedAck
		if strings.HasPrefix(name, "release") {
			handler = r.feedRelease
		}
		if result, _ := call(t, handler, args); !result.IsError {
			t.Errorf("%s: answered", name)
		}
	}
	if result, _ := call(t, r.feedDelete, nil); !result.IsError {
		t.Error("a delete without a feed answered")
	}
}

func TestNotesTools(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}

	result, text := call(t, r.notesAppend, map[string]any{
		"collection": "srb-cases", "source_feed": "srb",
		"items": []any{map[string]any{"kind": "case", "text": "a"}, map[string]any{"kind": "tip"}},
	})
	if result.IsError || !strings.Contains(text, `"first_seq":1`) || !strings.Contains(text, `"last_seq":2`) {
		t.Fatalf("append: %s", text)
	}
	// An object sent as JSON text is taken as the object; text of anything else is not.
	if result, text := call(t, r.notesAppend, map[string]any{"collection": "srb-cases", "items": []any{`{"kind":"text"}`}}); result.IsError ||
		!strings.Contains(text, `"first_seq":3`) {
		t.Errorf("an object as text: %s", text)
	}
	if result, _ := call(t, r.notesAppend, map[string]any{"collection": "srb-cases", "items": []any{"[1]"}}); !result.IsError {
		t.Error("JSON text of a list was taken as a record")
	}

	result, text = call(t, r.notesRead, map[string]any{"collection": "srb-cases", "filter": map[string]any{"kind": "tip"}})
	if result.IsError || !strings.Contains(text, `"kind":"tip"`) || strings.Contains(text, `"kind":"case"`) ||
		!strings.Contains(text, `"source_feed":"srb"`) {
		t.Errorf("read: %s", text)
	}

	_, text = call(t, r.notesCollections, nil)
	if !strings.Contains(text, `"name":"srb-cases"`) || !strings.Contains(text, `"count":3`) {
		t.Errorf("collections: %s", text)
	}

	for name, args := range map[string]map[string]any{
		"no collection":     {"items": []any{map[string]any{}}},
		"items not a list":  {"collection": "x", "items": "a"},
		"an item not a map": {"collection": "x", "items": []any{"a"}},
		"a bad name":        {"collection": "Bad", "items": []any{map[string]any{}}},
	} {
		if result, _ := call(t, r.notesAppend, args); !result.IsError {
			t.Errorf("append %s: answered", name)
		}
	}
	for name, args := range map[string]map[string]any{
		"no collection":      {},
		"a filter not a map": {"collection": "x", "filter": "a"},
		"a bad name":         {"collection": "Bad"},
	} {
		if result, _ := call(t, r.notesRead, args); !result.IsError {
			t.Errorf("read %s: answered", name)
		}
	}

	empty := feedOptions(t)
	if _, text := call(t, (&registry{opts: empty}).notesCollections, nil); !strings.Contains(text, `"collections":[]`) {
		t.Errorf("no collections: %s", text)
	}
}

// A bounded feed is one date slice of a big topic: it never answers messages from its end
// on, the read that reaches the end has no more, and later messages do not wake it.
func TestBoundedFeed(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}
	user := userOf(opts)
	day := func(d int) time.Time { return time.Date(2026, 10, d, 12, 0, 0, 0, time.UTC) }
	user.messages = []telegram.Message{{ID: 10, Date: day(1)}, {ID: 11, Date: day(2)}, {ID: 12, Date: day(3)}}
	user.more = true

	create := map[string]any{"feed": "slice-1", "chat_id": "https://t.me/accounting/8", "start_min_id": float64(9),
		"end": "2026-10-03"}
	if result, text := call(t, r.feedCreate, create); result.IsError || !strings.Contains(text, `"end":"2026-10-03T00:00:00Z"`) ||
		!strings.Contains(text, `"start_min_id":9`) {
		t.Fatalf("create: %s", text)
	}
	if result, text := call(t, r.feedCreate, create); result.IsError || !strings.Contains(text, `"created":false`) {
		t.Errorf("the same bounded feed again: %s", text)
	}
	create["end"] = "2026-10-04"
	if result, _ := call(t, r.feedCreate, create); !result.IsError {
		t.Error("the same name with another end was taken")
	}
	create["end"] = "soon"
	if result, text := call(t, r.feedCreate, create); !result.IsError || !strings.Contains(text, "end \"soon\"") {
		t.Errorf("a bad end: %s", text)
	}
	if result, _ := call(t, r.feedCreate, map[string]any{"feed": "slice-0", "chat_id": "-1001111111111",
		"start": "2026-10-03", "end": "2026-10-03"}); !result.IsError {
		t.Error("a feed that ends where it starts was taken")
	}

	// Telegram has more, but past the end: the slice is done.
	result, text := call(t, r.feedRead, map[string]any{"feed": "slice-1", "holder": "a"})
	if result.IsError || !strings.Contains(text, `"count":2`) || !strings.Contains(text, `"has_more":false`) ||
		!strings.Contains(text, `"at_end":true`) || strings.Contains(text, `"i":12`) {
		t.Fatalf("a read to the end: %s", text)
	}
	if result, text := call(t, r.feedAck, map[string]any{"feed": "slice-1", "up_to_id": float64(11), "holder": "a"}); result.IsError ||
		!strings.Contains(text, `"caught_up":true`) {
		t.Fatalf("ack: %s", text)
	}

	// Newer messages, all past the end, leave it caught up.
	user.messages = []telegram.Message{{ID: 12, Date: day(3)}, {ID: 13, Date: day(4)}}
	result, text = call(t, r.feedRead, map[string]any{"feed": "slice-1", "holder": "a"})
	if result.IsError || !strings.Contains(text, `"count":0`) || !strings.Contains(text, `"at_end":true`) {
		t.Fatalf("a read past the end: %s", text)
	}
	if _, text := call(t, r.feedList, nil); !strings.Contains(text, `"caught_up":true`) || !strings.Contains(text, `"end":"2026-10-03T00:00:00Z"`) {
		t.Errorf("list: %s", text)
	}

	// A batch cut by max_bytes before the end is not at the end yet.
	user.messages = sampleMessages(100)
	if result, text := call(t, r.feedCreate, map[string]any{"feed": "slice-2", "chat_id": "-1001111111111",
		"start_min_id": float64(1), "end": "2027-01-01"}); result.IsError {
		t.Fatal(text)
	}
	result, text = call(t, r.feedRead, map[string]any{"feed": "slice-2", "max_bytes": float64(2048)})
	if result.IsError || !strings.Contains(text, `"has_more":true`) || strings.Contains(text, `"at_end"`) {
		t.Errorf("a cut batch: %s", text[:min(len(text), 300)])
	}
}

// The list says how much is left in each feed: one count per feed, bounded by the cursor
// or the start, the thread and the end, reused for a minute, left out when it fails.
func TestFeedRemaining(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}
	user := userOf(opts)
	user.count = 1234
	counted := map[string]any{"with_remaining": true}

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "slice", "chat_id": "https://t.me/accounting/8",
		"start": "2026-10-01", "end": "2026-11-01"}); result.IsError {
		t.Fatal(text)
	}
	// Not counted unless asked: a list asked often must not ask Telegram as often.
	if _, text := call(t, r.feedList, nil); strings.Contains(text, `"remaining"`) || len(user.counted) != 0 {
		t.Fatalf("a plain list counted: %s", text)
	}
	_, text := call(t, r.feedList, counted)
	if !strings.Contains(text, `"remaining":1234`) || len(user.counted) != 1 {
		t.Fatalf("list: %s", text)
	}
	part := user.counted[0]
	if part.ThreadID != 8 || part.MinID != 0 || !part.Since.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) ||
		!part.Before.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("the count asked for %+v", part)
	}

	// Asked again at once: from the cache.
	if _, text := call(t, r.feedList, counted); !strings.Contains(text, `"remaining":1234`) || len(user.counted) != 1 {
		t.Errorf("a second list asked Telegram again (%d counts)", len(user.counted))
	}

	// Once the cursor moves, the count is of what is after it.
	user.messages = []telegram.Message{{ID: 50, Date: time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)}}
	if result, text := call(t, r.feedRead, map[string]any{"feed": "slice"}); result.IsError {
		t.Fatal(text)
	}
	if result, text := call(t, r.feedAck, map[string]any{"feed": "slice", "up_to_id": float64(50)}); result.IsError {
		t.Fatal(text)
	}
	user.count = 1233
	if _, text := call(t, r.feedList, counted); !strings.Contains(text, `"remaining":1233`) || len(user.counted) != 2 ||
		user.counted[1].MinID != 50 || !user.counted[1].Since.IsZero() {
		t.Errorf("after an ack: %s, %+v", text, user.counted)
	}

	// A count that has aged is asked again; one that fails is left out.
	r.remaining.mu.Lock()
	for key, entry := range r.remaining.entries {
		entry.at = entry.at.Add(-2 * countTTL)
		r.remaining.entries[key] = entry
	}
	r.remaining.mu.Unlock()
	user.countErr = errors.New("FLOOD_WAIT")
	if _, text := call(t, r.feedList, counted); strings.Contains(text, `"remaining"`) || len(user.counted) != 3 {
		t.Errorf("a failed count: %s", text)
	}

	// A chat the account may no longer read is not counted.
	if _, err := opts.Rules.Set(access.AccountOwner(mainAccount), readableChat, access.None, ""); err != nil {
		t.Fatal(err)
	}
	user.countErr = nil
	if _, text := call(t, r.feedList, counted); strings.Contains(text, `"remaining"`) {
		t.Errorf("a chat no longer allowed was counted: %s", text)
	}
}
