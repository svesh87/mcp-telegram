package transport

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/notes"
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
	journal, err := notes.Open(filepath.Join(t.TempDir(), notes.Dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := journal.Append("cases", []map[string]any{{"kind": "case"}}, ""); err != nil {
		t.Fatal(err)
	}

	s.web.Feeds, s.web.Notes = store, journal
	return s
}

// The owner sees how far the scheduled readers got, and can delete a feed or clear a
// collection after typing its name.
func TestTheAccountsPageShowsTheAgentsProgress(t *testing.T) {
	s := withProgress(t)

	body := s.serve(get("/accounts")).Body.String()
	for _, want := range []string{"Фиды", "srb-cases", "ветка 8", "ещё не подтверждено", "свободен", "Заметки", "cases",
		testPublicURL + "/feeds/srb-cases/delete", testPublicURL + "/notes/cases/clear"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not show %q", want)
		}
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

	if body := s.serve(get("/notes/cases/clear")).Body.String(); !strings.Contains(body, `name="confirm"`) {
		t.Error("the collection's confirmation is missing")
	}
	if recorder := s.serve(post("/notes/cases/clear", url.Values{"confirm": {"x"}})); recorder.Code != http.StatusBadRequest {
		t.Errorf("an unconfirmed clear answered %d", recorder.Code)
	}
	if recorder := s.serve(post("/notes/cases/clear", url.Values{"confirm": {"cases"}})); recorder.Code != http.StatusSeeOther {
		t.Errorf("a confirmed clear answered %d", recorder.Code)
	}
	if recorder := s.serve(post("/notes/cases/clear", url.Values{"confirm": {"cases"}})); recorder.Code != http.StatusNotFound {
		t.Errorf("a second clear answered %d", recorder.Code)
	}
	if !strings.Contains(s.log.String(), "feed deleted") || !strings.Contains(s.log.String(), "notes cleared") {
		t.Error("the changes were not logged")
	}

	body = s.serve(get("/accounts")).Body.String()
	if !strings.Contains(body, "Фидов пока нет") || !strings.Contains(body, "Коллекций пока нет") {
		t.Error("the empty sections are not said so")
	}
}

func TestWithoutFeedsAndNotes(t *testing.T) {
	s := newSite(t)
	if body := s.serve(get("/accounts")).Body.String(); strings.Contains(body, "Фиды") {
		t.Error("feeds are shown on a server without them")
	}
	for _, path := range []string{"/feeds/x/delete", "/notes/x/clear"} {
		if recorder := s.serve(get(path)); recorder.Code != http.StatusNotFound {
			t.Errorf("GET %s answered %d", path, recorder.Code)
		}
		if recorder := s.serve(post(path, url.Values{"confirm": {"x"}})); recorder.Code != http.StatusNotFound {
			t.Errorf("POST %s answered %d", path, recorder.Code)
		}
	}
}
