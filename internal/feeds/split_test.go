package feeds

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func day(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }

// acknowledged makes the feed of spec() stand at message 50 of November 1st.
func acknowledged(t *testing.T, store *Store) {
	t.Helper()
	if _, _, err := store.Create(spec()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Lease("forum-cases", "a", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Serve("forum-cases", "a", []Served{{ID: 50, Date: day(1)}}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Ack("forum-cases", "a", 50); err != nil {
		t.Fatal(err)
	}
	if err := store.Describe("forum-cases", "accounting", "visas"); err != nil {
		t.Fatal(err)
	}
}

// A feed is cut into slices: the first goes on from its cursor, the rest start at the
// dates, the last never ends, and the feed itself is gone, on disk as well.
func TestSplit(t *testing.T) {
	store, path, _ := openTemp(t)
	acknowledged(t, store)

	slices, err := store.Split("forum-cases", []time.Time{day(2), day(3)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(slices) != 3 {
		t.Fatalf("Split made %d slices", len(slices))
	}
	first, second, last := slices[0], slices[1], slices[2]
	if first.Name != "forum-cases-1" || first.CursorID != 50 || first.CursorDate == nil || !first.CursorDate.Equal(day(1)) ||
		first.StartDate == nil || !first.StartDate.Equal(start) || first.End == nil || !first.End.Equal(day(2)) {
		t.Errorf("the first slice is %+v", first)
	}
	if second.Name != "forum-cases-2" || second.CursorID != 0 || !second.StartDate.Equal(day(2)) || !second.End.Equal(day(3)) {
		t.Errorf("the second slice is %+v", second)
	}
	if last.Name != "forum-cases-3" || !last.StartDate.Equal(day(3)) || last.End != nil {
		t.Errorf("the last slice is %+v", last)
	}
	for _, slice := range slices {
		if slice.ChatID != -1001234567891 || slice.ThreadID != 8 || slice.Account != "100200300" ||
			slice.ChatTitle != "accounting" || slice.ThreadTitle != "visas" || slice.CaughtUp {
			t.Errorf("slice %s is %+v", slice.Name, slice)
		}
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Get("forum-cases"); ok {
		t.Error("the split feed is still on disk")
	}
	if list := reopened.List(); len(list) != 3 {
		t.Errorf("on disk: %+v", list)
	}
}

func TestSplitRefusals(t *testing.T) {
	store, _, clock := openTemp(t)
	acknowledged(t, store)

	for name, at := range map[string][]time.Time{
		"no dates":                         nil,
		"dates that do not grow":           {day(3), day(2)},
		"the same date twice":              {day(3), day(3)},
		"a date before the cursor's date":  {day(1).Add(-time.Hour)},
		"a date at the cursor's date":      {day(1)},
		"a date after, then one before it": {day(4), day(1)},
	} {
		if _, err := store.Split("forum-cases", at, nil); err == nil {
			t.Errorf("%s: split", name)
		}
	}
	if _, err := store.Split("nothing", []time.Time{day(5)}, nil); err == nil || !strings.Contains(err.Error(), "no feed") {
		t.Errorf("an unknown feed: %v", err)
	}

	// A live lease keeps the feed whole; one that ran out does not.
	if _, err := store.Lease("forum-cases", "run", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Split("forum-cases", []time.Time{day(5)}, nil); err == nil || !strings.Contains(err.Error(), "leased by run") {
		t.Errorf("a leased feed: %v", err)
	}
	*clock = clock.Add(2 * time.Hour)

	// A slice name taken by another feed.
	taken := spec()
	taken.Name = "forum-cases-2"
	if _, _, err := store.Create(taken); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Split("forum-cases", []time.Time{day(5)}, nil); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a taken slice name: %v", err)
	}
	if _, ok := store.Get("forum-cases"); !ok {
		t.Error("a refused split took the feed away")
	}
	if err := store.Delete("forum-cases-2"); err != nil {
		t.Fatal(err)
	}

	// A name too long for its slices.
	long := spec()
	long.Name = strings.Repeat("a", 47)
	if _, _, err := store.Create(long); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Split(long.Name, []time.Time{day(5)}, nil); err == nil || !strings.Contains(err.Error(), "cannot be split") {
		t.Errorf("a name too long: %v", err)
	}

	// A file that cannot be written keeps the feed as it was.
	store.path = filepath.Join(t.TempDir(), "missing", FileName)
	if _, err := store.Split("forum-cases", []time.Time{day(5)}, nil); err == nil {
		t.Error("a split that could not be saved succeeded")
	}
	if _, ok := store.Get("forum-cases"); !ok {
		t.Error("a split that was not saved took the feed away")
	}
	if _, ok := store.Get("forum-cases-1"); ok {
		t.Error("a split that was not saved left its slices")
	}
}

// A feed that starts after a message has no date of its own: the caller's date of that
// message is what the dates are checked against, and without one they are taken.
func TestSplitAfterAMessage(t *testing.T) {
	store, _, _ := openTemp(t)
	end := day(10)
	if _, _, err := store.Create(Spec{Name: "slice", Account: "1", ChatID: -1001, StartMinID: 40, End: &end}); err != nil {
		t.Fatal(err)
	}

	from := day(3)
	if _, err := store.Split("slice", []time.Time{day(2)}, &from); err == nil {
		t.Error("a date before the message the feed starts after was taken")
	}
	// The dates have to stay before the end of a bounded feed.
	if _, err := store.Split("slice", []time.Time{day(5), day(10)}, nil); err == nil || !strings.Contains(err.Error(), "end") {
		t.Errorf("a date at the end: %v", err)
	}

	slices, err := store.Split("slice", []time.Time{day(5)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices[0].StartMinID != 40 || slices[0].StartDate != nil || !slices[0].End.Equal(day(5)) || slices[0].Position() != 40 {
		t.Errorf("the first slice is %+v", slices[0])
	}
	// The last slice ends where the feed did.
	if slices[1].End == nil || !slices[1].End.Equal(end) || !slices[1].StartDate.Equal(day(5)) || slices[1].Position() != 0 {
		t.Errorf("the last slice is %+v", slices[1])
	}
}

// caughtUp marks feeds as read to their end, as a read and an acknowledgement would.
func caughtUp(store *Store, names ...string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, name := range names {
		store.feeds[name].CaughtUp = true
	}
}

// standAt moves a feed's cursor, as a read and an acknowledgement would.
func standAt(store *Store, name string, id int, date time.Time) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.feeds[name].CursorID, store.feeds[name].CursorDate = id, &date
}

// Slices that caught up merge back into one feed that goes on from the newest cursor.
func TestMerge(t *testing.T) {
	store, path, _ := openTemp(t)
	acknowledged(t, store)
	if _, err := store.Split("forum-cases", []time.Time{day(2), day(3)}, nil); err != nil {
		t.Fatal(err)
	}
	standAt(store, "forum-cases-1", 60, day(1))
	standAt(store, "forum-cases-2", 75, day(2))
	slices := []string{"forum-cases-1", "forum-cases-2", "forum-cases-3"}

	// Not all caught up: the unread would be skipped.
	caughtUp(store, "forum-cases-1", "forum-cases-2")
	if _, err := store.Merge(slices, ""); err == nil || !strings.Contains(err.Error(), "forum-cases-3 has not caught up") {
		t.Errorf("a slice behind: %v", err)
	}
	caughtUp(store, "forum-cases-3")

	merged, err := store.Merge(append(slices, "forum-cases-1", " "), "")
	if err != nil {
		t.Fatal(err)
	}
	if merged.Name != "forum-cases" || merged.CursorID != 75 || merged.StartMinID != 75 || merged.StartDate != nil ||
		merged.CursorDate == nil || !merged.CursorDate.Equal(day(2)) || merged.End != nil || !merged.CaughtUp ||
		merged.ThreadID != 8 || merged.ChatTitle != "accounting" || merged.ThreadTitle != "visas" {
		t.Errorf("merged into %+v", merged)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if list := reopened.List(); len(list) != 1 || list[0].Name != "forum-cases" || list[0].CursorID != 75 {
		t.Errorf("on disk: %+v", list)
	}
}

func TestMergeRefusals(t *testing.T) {
	store, _, clock := openTemp(t)
	for _, name := range []string{"cases-1", "cases-2", "other-1", "taken"} {
		feed := spec()
		feed.Name = name
		if name == "other-1" {
			feed.ThreadID = 9
		}
		if _, _, err := store.Create(feed); err != nil {
			t.Fatal(err)
		}
	}
	caughtUp(store, "cases-1", "cases-2", "other-1", "taken")

	for name, args := range map[string]struct {
		feeds []string
		name  string
		want  string
	}{
		"one feed":          {[]string{"cases-1", "cases-1"}, "", "at least two"},
		"an unknown feed":   {[]string{"cases-1", "nothing"}, "x", "no feed"},
		"another thread":    {[]string{"cases-1", "other-1"}, "x", "different"},
		"a taken name":      {[]string{"cases-1", "cases-2"}, "taken", "already exists"},
		"a bad name":        {[]string{"cases-1", "cases-2"}, "Bad", "cannot name"},
		"nothing in common": {[]string{"cases-1", "taken"}, "", "nothing in common"},
	} {
		if _, err := store.Merge(args.feeds, args.name); err == nil || !strings.Contains(err.Error(), args.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The name of one of the slices is free for the merged feed.
	if merged, err := store.Merge([]string{"cases-1", "cases-2"}, "cases-1"); err != nil || merged.Name != "cases-1" {
		t.Errorf("a merge into a slice's name: (%+v, %v)", merged, err)
	}
	if _, ok := store.Get("cases-2"); ok {
		t.Error("a merged slice is still there")
	}

	// A live lease keeps the slices apart.
	for _, name := range []string{"cases-a", "cases-b"} {
		feed := spec()
		feed.Name = name
		if _, _, err := store.Create(feed); err != nil {
			t.Fatal(err)
		}
	}
	caughtUp(store, "cases-a", "cases-b")
	if _, err := store.Lease("cases-b", "run", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Merge([]string{"cases-a", "cases-b"}, "cases-ab"); err == nil || !strings.Contains(err.Error(), "leased by run") {
		t.Errorf("a leased slice: %v", err)
	}
	*clock = clock.Add(2 * time.Hour)

	// A file that cannot be written keeps the slices.
	store.path = filepath.Join(t.TempDir(), "missing", FileName)
	if _, err := store.Merge([]string{"cases-a", "cases-b"}, "cases-ab"); err == nil {
		t.Error("a merge that could not be saved succeeded")
	}
	if _, ok := store.Get("cases-a"); !ok {
		t.Error("a merge that was not saved took a slice away")
	}
	if _, ok := store.Get("cases-ab"); ok {
		t.Error("a merge that was not saved left the merged feed")
	}
}

// Bounded slices merge into a feed bounded by the latest end; slices that never had a
// message merge into a feed from the earliest start.
func TestMergeBoundsAndStarts(t *testing.T) {
	store, _, _ := openTemp(t)
	for i, end := range []time.Time{day(5), day(7)} {
		from, until := day(1+2*i), end
		if _, _, err := store.Create(Spec{Name: SliceName("q", i+1), Account: "1", ChatID: -1001, StartDate: &from, End: &until}); err != nil {
			t.Fatal(err)
		}
	}
	caughtUp(store, "q-1", "q-2")

	merged, err := store.Merge([]string{"q-2", "q-1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if merged.Name != "q" || merged.End == nil || !merged.End.Equal(day(7)) || merged.StartDate == nil ||
		!merged.StartDate.Equal(day(1)) || merged.Position() != 0 {
		t.Errorf("merged into %+v", merged)
	}
}

func TestMergedName(t *testing.T) {
	for want, names := range map[string][]string{
		"forum":      {"forum-1", "forum-2", "forum-12"},
		"forum-a":    {"forum-a-1", "forum-a"},
		"srb":        {"srb-cases-1", "srb-tips-2"},
		"":           {"abc-1", "xyz-2"},
		"just-names": {"just-names", "just-names"},
	} {
		if got := MergedName(names); got != want {
			t.Errorf("MergedName(%v) = %q, want %q", names, got, want)
		}
	}
}
