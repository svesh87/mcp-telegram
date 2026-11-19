package tools

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

func october(d int) time.Time { return time.Date(2026, 10, d, 12, 0, 0, 0, time.UTC) }

// readToTheEnd reads a feed whole and acknowledges all of it, as a run that finished would.
func readToTheEnd(t *testing.T, r *registry, feed string, messages ...telegram.Message) {
	t.Helper()
	user := userOf(r.opts)
	user.messages, user.more = messages, false
	result, text := call(t, r.feedRead, map[string]any{"feed": feed, "holder": "run"})
	if result.IsError || strings.Contains(text, `"has_more":true`) {
		t.Fatalf("read %s: %s", feed, text)
	}
	if last := lastIDOf(text); last > 0 {
		if result, text := call(t, r.feedAck, map[string]any{"feed": feed, "up_to_id": float64(last), "holder": "run"}); result.IsError {
			t.Fatalf("ack %s: %s", feed, text)
		}
	}
	if got, _ := r.opts.Feeds.Get(feed); !got.CaughtUp {
		t.Fatalf("%s did not catch up: %+v", feed, got)
	}
}

func lastIDOf(text string) int {
	var last int
	if _, value, ok := strings.Cut(text, `"last_id":`); ok {
		for _, c := range value {
			if c < '0' || c > '9' {
				break
			}
			last = last*10 + int(c-'0')
		}
	}
	return last
}

// The round this was made for: a big topic read by one feed is cut into slices that are
// read in parallel, and once every slice caught up they become one feed again, which goes
// on from the newest message the slices acknowledged.
func TestFeedSplitAndMerge(t *testing.T) {
	opts := feedOptions(t)
	opts.AllowWrite = true
	r := &registry{opts: opts}
	user := userOf(opts)

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "forum", "chat_id": "https://t.me/accounting/8",
		"start": "2026-10-01"}); result.IsError {
		t.Fatal(text)
	}
	readToTheEnd(t, r, "forum", telegram.Message{ID: 50, Date: october(2)})

	result, text := call(t, r.feedSplit, map[string]any{"feed": "forum", "at": []any{"2026-10-10", "2026-10-20T00:00:00Z"}})
	if result.IsError {
		t.Fatal(text)
	}
	for _, want := range []string{`"split":"forum"`, `"name":"forum-1"`, `"name":"forum-2"`, `"name":"forum-3"`,
		`"cursor_id":50`, `"end":"2026-10-10T00:00:00Z"`, `"start_date":"2026-10-20T00:00:00Z"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the split does not say %s: %s", want, text)
		}
	}
	if _, ok := opts.Feeds.Get("forum"); ok {
		t.Error("the split feed is still there")
	}

	// Not every slice caught up: nothing merges.
	readToTheEnd(t, r, "forum-1", telegram.Message{ID: 51, Date: october(5)}, telegram.Message{ID: 60, Date: october(12)})
	if result, text := call(t, r.feedMerge, map[string]any{"feeds": []any{"forum-1", "forum-2", "forum-3"}}); !result.IsError ||
		!strings.Contains(text, "has not caught up") {
		t.Errorf("a merge of slices behind: %s", text)
	}
	readToTheEnd(t, r, "forum-2", telegram.Message{ID: 60, Date: october(12)}, telegram.Message{ID: 70, Date: october(25)})
	readToTheEnd(t, r, "forum-3", telegram.Message{ID: 70, Date: october(25)})

	result, text = call(t, r.feedMerge, map[string]any{"feeds": []any{"forum-1", "forum-2", "forum-3"}})
	if result.IsError || !strings.Contains(text, `"name":"forum"`) || !strings.Contains(text, `"cursor_id":70`) ||
		!strings.Contains(text, `"start_min_id":70`) || !strings.Contains(text, `"caught_up":true`) ||
		!strings.Contains(text, `"merged":["forum-1","forum-2","forum-3"]`) {
		t.Fatalf("merge: %s", text)
	}
	if list := opts.Feeds.List(); len(list) != 1 || list[0].Name != "forum" {
		t.Errorf("after the merge: %+v", list)
	}

	// The merged feed reads on after the newest message the slices acknowledged.
	user.messages = []telegram.Message{{ID: 71, Date: october(26)}}
	if result, text := call(t, r.feedRead, map[string]any{"feed": "forum"}); result.IsError || user.historyOpts.MinID != 70 {
		t.Errorf("the merged feed read from %d: %s", user.historyOpts.MinID, text)
	}
}

func TestFeedSplitRefusals(t *testing.T) {
	opts := feedOptions(t)
	opts.AllowWrite = true
	r := &registry{opts: opts}

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "forum", "chat_id": "-1001111111111",
		"start": "2026-10-01"}); result.IsError {
		t.Fatal(text)
	}

	for name, args := range map[string]map[string]any{
		"no feed":                 {"at": []any{"2026-10-10"}},
		"no dates":                {"feed": "forum"},
		"empty dates":             {"feed": "forum", "at": []any{" "}},
		"dates not a list":        {"feed": "forum", "at": float64(3)},
		"a date not a string":     {"feed": "forum", "at": []any{float64(3)}},
		"not a date":              {"feed": "forum", "at": []any{"soon"}},
		"an unknown feed":         {"feed": "nothing", "at": []any{"2026-10-10"}},
		"dates that do not grow":  {"feed": "forum", "at": []any{"2026-10-20", "2026-10-10"}},
		"a date before the start": {"feed": "forum", "at": []any{"2026-09-30"}},
	} {
		if result, _ := call(t, r.feedSplit, args); !result.IsError {
			t.Errorf("%s: split", name)
		}
	}

	// A feed under a live lease stays whole.
	if result, text := call(t, r.feedRead, map[string]any{"feed": "forum", "holder": "run"}); result.IsError {
		t.Fatal(text)
	}
	if result, text := call(t, r.feedSplit, map[string]any{"feed": "forum", "at": "2026-10-10"}); !result.IsError ||
		!strings.Contains(text, "leased by run") {
		t.Errorf("a leased feed: %s", text)
	}
	if result, text := call(t, r.feedRelease, map[string]any{"feed": "forum", "holder": "run"}); result.IsError {
		t.Fatal(text)
	}

	// A slice name taken by another feed.
	if result, text := call(t, r.feedCreate, map[string]any{"feed": "forum-2", "chat_id": "-1001111111111",
		"start": "2026-10-01"}); result.IsError {
		t.Fatal(text)
	}
	if result, text := call(t, r.feedSplit, map[string]any{"feed": "forum", "at": "2026-10-10"}); !result.IsError ||
		!strings.Contains(text, "already exists") {
		t.Errorf("a taken slice name: %s", text)
	}

	// Dates given as one string with commas are a list too.
	if result, text := call(t, r.feedSplit, map[string]any{"feed": "forum-2", "at": "2026-10-10, 2026-10-20"}); result.IsError ||
		!strings.Contains(text, `"name":"forum-2-3"`) {
		t.Errorf("dates as one string: %s", text)
	}
}

// A feed that starts after a message is checked against the date of that message, when the
// account can find it.
func TestFeedSplitAfterAMessage(t *testing.T) {
	opts := feedOptions(t)
	opts.AllowWrite = true
	r := &registry{opts: opts}
	user := userOf(opts)
	user.earlier = []telegram.Message{{ID: 40, Date: october(15)}}

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "later", "chat_id": "-1001111111111",
		"start_min_id": float64(40)}); result.IsError {
		t.Fatal(text)
	}
	if result, text := call(t, r.feedSplit, map[string]any{"feed": "later", "at": []any{"2026-10-10"}}); !result.IsError ||
		!strings.Contains(text, "not after where feed later stands") {
		t.Errorf("a date before the first message: %s", text)
	}
	if len(user.lookedUp) != 1 || user.lookedUp[0][0] != 40 {
		t.Errorf("looked up %v", user.lookedUp)
	}

	// Without the date the split goes ahead: the check is only as good as what is known.
	user.earlierErr = errors.New("FLOOD_WAIT")
	if result, text := call(t, r.feedSplit, map[string]any{"feed": "later", "at": []any{"2026-10-10"}}); result.IsError {
		t.Errorf("a split without the message's date: %s", text)
	}

	// A feed whose account is gone does not ask Telegram.
	if _, _, err := opts.Feeds.Create(feeds.Spec{Name: "orphan", Account: "gone", ChatID: readableChat, StartMinID: 1}); err != nil {
		t.Fatal(err)
	}
	asked := len(user.lookedUp)
	if result, text := call(t, r.feedSplit, map[string]any{"feed": "orphan", "at": []any{"2026-10-10"}}); result.IsError ||
		len(user.lookedUp) != asked {
		t.Errorf("an orphaned feed: %s", text)
	}
}

func TestFeedMergeRefusals(t *testing.T) {
	opts := feedOptions(t)
	opts.AllowWrite = true
	r := &registry{opts: opts}

	for _, args := range []map[string]any{
		{"feed": "a-1", "chat_id": "-1001111111111", "start_min_id": float64(1)},
		{"feed": "a-2", "chat_id": "-1002222222222", "start_min_id": float64(1)},
	} {
		if result, text := call(t, r.feedCreate, args); result.IsError {
			t.Fatal(text)
		}
	}
	readToTheEnd(t, r, "a-1")
	readToTheEnd(t, r, "a-2")

	for name, args := range map[string]map[string]any{
		"no feeds":            {},
		"feeds not a list":    {"feeds": float64(1)},
		"one feed":            {"feeds": []any{"a-1"}},
		"an unknown feed":     {"feeds": []any{"a-1", "b-1"}},
		"different chats":     {"feeds": []any{"a-1", "a-2"}},
		"a bad name":          {"feeds": []any{"a-1", "a-2"}, "name": "A"},
		"a feed not a string": {"feeds": []any{"a-1", true}},
	} {
		if result, _ := call(t, r.feedMerge, args); !result.IsError {
			t.Errorf("%s: merged", name)
		}
	}
	if list := opts.Feeds.List(); len(list) != 2 {
		t.Errorf("a refused merge changed the feeds: %+v", list)
	}
}

// A feed made with start_min_id stands at that message until the first acknowledgement:
// the list says so instead of an empty cursor.
func TestFeedListCursorOfAStartMessage(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}

	if result, text := call(t, r.feedCreate, map[string]any{"feed": "after", "chat_id": "-1001111111111",
		"start_min_id": float64(40)}); result.IsError {
		t.Fatal(text)
	}
	if result, text := call(t, r.feedCreate, map[string]any{"feed": "dated", "chat_id": "-1001111111111",
		"start": "2026-10-01"}); result.IsError {
		t.Fatal(text)
	}
	_, text := call(t, r.feedList, nil)
	if !strings.Contains(text, `"name":"after","account":"global","chat_id":-1001111111111,"start_min_id":40,"created_at"`) ||
		!strings.Contains(text, `"cursor_id":40`) {
		t.Errorf("the start message is not the cursor: %s", text)
	}
	if !strings.Contains(text, `"cursor_id":0`) {
		t.Errorf("a dated feed has a cursor: %s", text)
	}
	// The store keeps the cursor as it was: only an acknowledgement moves it.
	if feed, _ := opts.Feeds.Get("after"); feed.CursorID != 0 {
		t.Errorf("the list moved the cursor to %d", feed.CursorID)
	}
}

// has_new is told from the newest message of the chat (one request for an account's
// chats) or of the thread (one per thread), reused for a minute, and left out when it
// cannot be had.
func TestFeedListHasNew(t *testing.T) {
	opts := feedOptions(t)
	r := &registry{opts: opts}
	user := userOf(opts)
	user.latest = map[int64]telegram.Latest{readableChat: {ID: 45, Date: october(20)}}
	user.threadLatest = telegram.Latest{ID: 99, Date: october(20)}

	for _, args := range []map[string]any{
		{"feed": "chat-a", "chat_id": "-1001111111111", "start_min_id": float64(40)},
		{"feed": "chat-b", "chat_id": "-1001111111111", "start_min_id": float64(45)},
		{"feed": "topic", "chat_id": "https://t.me/accounting/8", "start": "2026-10-01"},
		{"feed": "late", "chat_id": "https://t.me/accounting/9", "start": "2026-10-25"},
	} {
		if result, text := call(t, r.feedCreate, args); result.IsError {
			t.Fatal(text)
		}
	}

	hasNewOf := func(text, feed string) string {
		_, rest, _ := strings.Cut(text, `"name":"`+feed+`"`)
		rest, _, _ = strings.Cut(rest, `"name":`)
		switch {
		case strings.Contains(rest, `"has_new":true`):
			return "true"
		case strings.Contains(rest, `"has_new":false`):
			return "false"
		default:
			return "none"
		}
	}

	_, text := call(t, r.feedList, nil)
	for feed, want := range map[string]string{"chat-a": "true", "chat-b": "false", "topic": "true", "late": "false"} {
		if got := hasNewOf(text, feed); got != want {
			t.Errorf("%s has_new %s, want %s: %s", feed, got, want, text)
		}
	}
	// One request for both feeds of the chat, one per thread.
	if len(user.latestAsked) != 1 || len(user.latestAsked[0]) != 1 || len(user.threadsAsked) != 2 {
		t.Errorf("asked %v and threads %v", user.latestAsked, user.threadsAsked)
	}

	// Asked again at once: from the cache.
	call(t, r.feedList, nil)
	if len(user.latestAsked) != 1 || len(user.threadsAsked) != 2 {
		t.Errorf("a second list asked again: %v, %v", user.latestAsked, user.threadsAsked)
	}

	// Once the minute is over Telegram is asked again; what fails is left out.
	r.latest.mu.Lock()
	for key, entry := range r.latest.entries {
		entry.at = entry.at.Add(-2 * latestTTL)
		r.latest.entries[key] = entry
	}
	r.latest.mu.Unlock()
	user.latestErr = errors.New("FLOOD_WAIT")
	if _, text := call(t, r.feedList, nil); strings.Contains(text, `"has_new"`) || len(user.latestAsked) != 2 {
		t.Errorf("a failed lookup: %s", text)
	}

	// A chat the account may no longer read is not asked about.
	if _, err := opts.Rules.Set(access.AccountOwner(mainAccount), readableChat, access.None, ""); err != nil {
		t.Fatal(err)
	}
	user.latestErr = nil
	if _, text := call(t, r.feedList, nil); strings.Contains(text, `"has_new"`) || len(user.latestAsked) != 2 {
		t.Errorf("a chat no longer allowed: %s", text)
	}

	// A feed whose account is gone is left out as well.
	if _, _, err := opts.Feeds.Create(feeds.Spec{Name: "orphan", Account: "gone", ChatID: readableChat, StartMinID: 1}); err != nil {
		t.Fatal(err)
	}
	if _, text := call(t, r.feedList, nil); strings.Contains(text, `"has_new"`) {
		t.Errorf("an orphaned feed: %s", text)
	}
}

func TestHasNew(t *testing.T) {
	start, end := october(10), october(20)
	newest := telegram.Latest{ID: 100, Date: october(15)}
	for name, c := range map[string]struct {
		feed    feeds.Feed
		newest  telegram.Latest
		fresh   bool
		unknown bool
	}{
		"after the cursor":          {feeds.Feed{CursorID: 90}, newest, true, false},
		"at the cursor":             {feeds.Feed{CursorID: 100}, newest, false, false},
		"after the start message":   {feeds.Feed{Spec: feeds.Spec{StartMinID: 99}}, newest, true, false},
		"from the start date":       {feeds.Feed{Spec: feeds.Spec{StartDate: &start}}, newest, true, false},
		"before the start date":     {feeds.Feed{Spec: feeds.Spec{StartDate: &end}}, newest, false, false},
		"no date to compare":        {feeds.Feed{Spec: feeds.Spec{StartDate: &start}}, telegram.Latest{ID: 5}, false, true},
		"an empty chat":             {feeds.Feed{CursorID: 90}, telegram.Latest{}, false, false},
		"a bounded feed caught up":  {feeds.Feed{Spec: feeds.Spec{End: &start}, CursorID: 1, CaughtUp: true}, newest, false, false},
		"a bounded feed, newest in": {feeds.Feed{Spec: feeds.Spec{End: &end}, CursorID: 90}, newest, true, false},
		"a bounded feed, newest past the end": {feeds.Feed{Spec: feeds.Spec{End: &start}, CursorID: 90}, newest,
			false, true},
		"no position at all": {feeds.Feed{}, newest, false, true},
	} {
		fresh, known := hasNew(c.feed, c.newest)
		if fresh != c.fresh || known == c.unknown {
			t.Errorf("%s: hasNew = (%v, %v)", name, fresh, known)
		}
	}
}
