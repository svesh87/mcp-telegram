package transport

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/svesh87/mcp-telegram/internal/feeds"
)

func withProgress(t *testing.T) *site {
	t.Helper()
	s := newSite(t)

	store, err := feeds.Open(filepath.Join(t.TempDir(), feeds.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Create(feeds.Spec{Name: "srb-cases", Account: "global", ChatID: groupChat, ThreadID: 8, StartMinID: 1}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	if _, _, err := store.Create(feeds.Spec{Name: "dated", Account: "global", ChatID: groupChat, StartDate: &start}); err != nil {
		t.Fatal(err)
	}

	s.web.Feeds = store
	return s
}

// The owner sees how far the scheduled readers got, and can delete a feed after typing its
// name.
func TestTheAccountsPageShowsTheAgentsProgress(t *testing.T) {
	s := withProgress(t)

	body := s.serve(get("/accounts")).Body.String()
	for _, want := range []string{"Фиды", "srb-cases", "ветка 8", "ещё не подтверждено", "свободен",
		testPublicURL + "/feeds/srb-cases/delete", testPublicURL + "/feeds/merge", `name="feed" value="srb-cases"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not show %q", want)
		}
	}
	if strings.Contains(body, "Заметки") || strings.Contains(body, "/notes/") {
		t.Error("the page still shows notes")
	}

	if body := s.serve(get("/feeds/srb-cases/delete")).Body.String(); !strings.Contains(body, `name="confirm"`) {
		t.Error("the feed's confirmation is missing")
	}
	if recorder := s.serve(post("/feeds/srb-cases/delete", url.Values{"confirm": {"other"}})); recorder.Code != http.StatusBadRequest {
		t.Errorf("an unconfirmed delete answered %d", recorder.Code)
	}
	if recorder := s.serve(post("/feeds/srb-cases/delete", url.Values{"confirm": {"srb-cases"}})); recorder.Code != http.StatusSeeOther {
		t.Errorf("a confirmed delete answered %d", recorder.Code)
	}
	if _, ok := s.web.Feeds.Get("srb-cases"); ok {
		t.Error("the feed is still there")
	}
	if recorder := s.serve(post("/feeds/srb-cases/delete", url.Values{"confirm": {"srb-cases"}})); recorder.Code != http.StatusNotFound {
		t.Errorf("a second delete answered %d", recorder.Code)
	}
	if recorder := s.serve(get("/feeds/srb-cases/delete")); recorder.Code != http.StatusNotFound {
		t.Errorf("a gone feed's confirmation answered %d", recorder.Code)
	}
	if !strings.Contains(s.log.String(), "feed deleted") {
		t.Error("the delete was not logged")
	}

	if err := s.web.Feeds.Delete("dated"); err != nil {
		t.Fatal(err)
	}
	body = s.serve(get("/accounts")).Body.String()
	if !strings.Contains(body, "Фидов пока нет") {
		t.Error("the empty section is not said so")
	}
}

// A feed made with start_min_id stands at that message until the first acknowledgement;
// one made with a date has no cursor until then.
func TestTheCursorOfAFeedThatStartsAfterAMessage(t *testing.T) {
	s := withProgress(t)
	if _, _, err := s.web.Feeds.Create(feeds.Spec{Name: "after", Account: "global", ChatID: groupChat, StartMinID: 4242}); err != nil {
		t.Fatal(err)
	}
	body := s.serve(get("/accounts")).Body.String()
	if !strings.Contains(body, "<td>4242</td>") || !strings.Contains(body, "ещё не подтверждено") {
		t.Errorf("the cursors are not shown as they stand: %s", body)
	}
}

// Ticked slices that caught up merge into one feed from the page; what the store refuses is
// shown on the page and changes nothing.
func TestMergingFeedsOnThePage(t *testing.T) {
	s := withProgress(t)
	end := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	for _, spec := range []feeds.Spec{
		{Name: "topic-1", Account: "global", ChatID: groupChat, ThreadID: 9, StartMinID: 10, End: &end},
		{Name: "topic-2", Account: "global", ChatID: groupChat, ThreadID: 9, StartDate: &end},
	} {
		if _, _, err := s.web.Feeds.Create(spec); err != nil {
			t.Fatal(err)
		}
	}

	// Slices that have not caught up stay as they are.
	recorder := s.serve(post("/feeds/merge", url.Values{"feed": {"topic-1", "topic-2"}}))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "Фиды не объединены") ||
		!strings.Contains(recorder.Body.String(), "has not caught up") || !strings.Contains(recorder.Body.String(), "topic-1") {
		t.Errorf("a refused merge answered %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := s.serve(post("/feeds/merge", url.Values{"feed": {"topic-1"}})); recorder.Code != http.StatusBadRequest {
		t.Errorf("a merge of one feed answered %d", recorder.Code)
	}

	for _, name := range []string{"topic-1", "topic-2"} {
		catchUp(t, s.web.Feeds, name)
	}
	if recorder := s.serve(post("/feeds/merge", url.Values{"feed": {"topic-1", "topic-2"}, "name": {""}})); recorder.Code != http.StatusSeeOther ||
		!strings.Contains(recorder.Header().Get("Location"), "done=feeds-merged") {
		t.Fatalf("a merge answered %d", recorder.Code)
	}
	merged, ok := s.web.Feeds.Get("topic")
	if !ok || merged.CursorID != 10 || merged.ThreadID != 9 || !merged.CaughtUp {
		t.Errorf("merged into %+v", merged)
	}
	if _, ok := s.web.Feeds.Get("topic-1"); ok {
		t.Error("a merged slice is still there")
	}
	if !strings.Contains(s.log.String(), "feeds merged") {
		t.Error("the merge was not logged")
	}
}

// catchUp reads a feed to its end with nothing in it, which leaves it caught up.
func catchUp(t *testing.T, store *feeds.Store, name string) {
	t.Helper()
	if _, err := store.Lease(name, "run", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Serve(name, "run", nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Release(name, "run"); err != nil {
		t.Fatal(err)
	}
}

func TestWithoutFeeds(t *testing.T) {
	s := newSite(t)
	if body := s.serve(get("/accounts")).Body.String(); strings.Contains(body, "Фиды") {
		t.Error("feeds are shown on a server without them")
	}
	if recorder := s.serve(get("/feeds/x/delete")); recorder.Code != http.StatusNotFound {
		t.Errorf("GET a feed's delete answered %d", recorder.Code)
	}
	for _, path := range []string{"/feeds/x/delete", "/feeds/merge"} {
		if recorder := s.serve(post(path, url.Values{"confirm": {"x"}})); recorder.Code != http.StatusNotFound {
			t.Errorf("POST %s answered %d", path, recorder.Code)
		}
	}
}
