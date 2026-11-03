package feeds

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var start = time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)

func openTemp(t *testing.T) (*Store, string, *time.Time) {
	t.Helper()
	path := filepath.Join(t.TempDir(), FileName)
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }
	return store, path, &clock
}

func spec() Spec {
	date := start
	return Spec{Name: "forum-cases", Account: "100200300", ChatID: -1001234567891, ThreadID: 8, StartDate: &date}
}

// Creating a feed twice with the same spec is the same feed; the name with another spec is
// refused, so a reader coming back never reads another chat under its old name.
func TestCreate(t *testing.T) {
	store, path, _ := openTemp(t)

	feed, created, err := store.Create(spec())
	if err != nil || !created || feed.CursorID != 0 {
		t.Fatalf("Create = (%+v, %v, %v)", feed, created, err)
	}
	if _, created, err := store.Create(spec()); err != nil || created {
		t.Errorf("the same feed again: (%v, %v)", created, err)
	}

	other := spec()
	other.ThreadID = 9
	if _, _, err := store.Create(other); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("another spec under the same name: %v", err)
	}

	for name, bad := range map[string]Spec{
		"a bad name": {Name: "Bad Name", StartMinID: 1},
		"no start":   {Name: "x"},
		"two starts": {Name: "x", StartMinID: 1, StartDate: &start},
	} {
		if _, _, err := store.Create(bad); err == nil {
			t.Errorf("%s was created", name)
		}
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the feeds file: %v %v", info, err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.Get("forum-cases"); !ok || got.ThreadID != 8 || !got.StartDate.Equal(start) {
		t.Errorf("read back %+v", got)
	}
}

// The full round: lease, serve, acknowledge part of it; the cursor moves only on the
// acknowledgement and never past what was read.
func TestLeaseServeAck(t *testing.T) {
	store, _, clock := openTemp(t)
	if _, _, err := store.Create(spec()); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Lease("forum-cases", "digest-1", 15*time.Minute); err != nil {
		t.Fatalf("Lease: %v", err)
	}
	served := []Served{{ID: 10, Date: start.Add(time.Hour)}, {ID: 11, Date: start.Add(2 * time.Hour)}, {ID: 12, Date: start.Add(3 * time.Hour)}}
	if _, err := store.Serve("forum-cases", "digest-1", served, false); err != nil {
		t.Fatal(err)
	}

	// Another run is kept off while the lease is alive.
	if _, err := store.Lease("forum-cases", "digest-2", time.Minute); err == nil || !strings.Contains(err.Error(), "busy until") {
		t.Errorf("a second holder: %v", err)
	}
	if _, err := store.Serve("forum-cases", "digest-2", nil, false); err == nil {
		t.Error("another holder recorded a read")
	}
	if _, err := store.Ack("forum-cases", "digest-2", 11); err == nil {
		t.Error("another holder acknowledged")
	}
	if _, err := store.Release("forum-cases", "digest-2"); err == nil {
		t.Error("another holder released")
	}

	if _, err := store.Ack("forum-cases", "digest-1", 13); err == nil || !strings.Contains(err.Error(), "past the last") {
		t.Errorf("an acknowledgement past the read: %v", err)
	}
	feed, err := store.Ack("forum-cases", "digest-1", 11)
	if err != nil {
		t.Fatalf("Ack: %v", err)
	}
	if feed.CursorID != 11 || !feed.CursorDate.Equal(start.Add(2*time.Hour)) || feed.Holder != "" || len(feed.Served) != 0 {
		t.Errorf("after the acknowledgement: %+v", feed)
	}

	// Going back is nothing, and needs no lease.
	if feed, err := store.Ack("forum-cases", "digest-3", 5); err != nil || feed.CursorID != 11 {
		t.Errorf("an acknowledgement behind the cursor: (%+v, %v)", feed, err)
	}
	// Forward without a lease is refused.
	if _, err := store.Ack("forum-cases", "digest-1", 12); err == nil || !strings.Contains(err.Error(), "not leased") {
		t.Errorf("an acknowledgement without a lease: %v", err)
	}

	// A lease that ran out lets another holder in, and what it was served is not the new
	// holder's to acknowledge.
	if _, err := store.Lease("forum-cases", "", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Serve("forum-cases", "", []Served{{ID: 20}}, true); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(2 * time.Minute)
	feed, err = store.Lease("forum-cases", "digest-2", time.Minute)
	if err != nil || feed.Holder != "digest-2" || len(feed.Served) != 0 {
		t.Errorf("a lease after one ran out: (%+v, %v)", feed, err)
	}
	if feed, err := store.Release("forum-cases", "digest-2"); err != nil || feed.Holder != "" {
		t.Errorf("Release = (%+v, %v)", feed, err)
	}

	if _, err := store.Lease("nothing", "x", time.Minute); err == nil {
		t.Error("an unknown feed was leased")
	}
}

// A feed is caught up only when a read reached the newest message and all it handed over
// was acknowledged; a read that hands over newer messages makes it behind again.
func TestCaughtUp(t *testing.T) {
	store, _, _ := openTemp(t)
	if _, _, err := store.Create(spec()); err != nil {
		t.Fatal(err)
	}
	read := func(served []Served, all bool) Feed {
		t.Helper()
		if _, err := store.Lease("forum-cases", "h", time.Minute); err != nil {
			t.Fatal(err)
		}
		feed, err := store.Serve("forum-cases", "h", served, all)
		if err != nil {
			t.Fatal(err)
		}
		return feed
	}

	// A first batch with more to come: behind, before and after the acknowledgement.
	if feed := read([]Served{{ID: 1}, {ID: 2}}, false); feed.CaughtUp {
		t.Error("caught up with more to read")
	}
	if feed, _ := store.Ack("forum-cases", "h", 2); feed.CaughtUp {
		t.Error("caught up after acknowledging a batch with more to come")
	}

	// The last batch, acknowledged only in part: still behind.
	read([]Served{{ID: 3}, {ID: 4}}, true)
	if feed, _ := store.Ack("forum-cases", "h", 3); feed.CaughtUp {
		t.Error("caught up with a message left unacknowledged")
	}

	// The last batch acknowledged whole: caught up.
	read([]Served{{ID: 4}}, true)
	if feed, _ := store.Ack("forum-cases", "h", 4); !feed.CaughtUp {
		t.Error("not caught up after acknowledging the end")
	}

	// A read that finds nothing new keeps it so; one that finds newer messages does not.
	if feed := read(nil, true); !feed.CaughtUp {
		t.Error("an empty read at the end made it behind")
	}
	if _, err := store.Release("forum-cases", "h"); err != nil {
		t.Fatal(err)
	}
	if feed := read([]Served{{ID: 5}}, true); feed.CaughtUp {
		t.Error("still caught up with a newer message handed over")
	}
}

func TestDescribe(t *testing.T) {
	store, path, _ := openTemp(t)
	if _, _, err := store.Create(spec()); err != nil {
		t.Fatal(err)
	}
	if err := store.Describe("forum-cases", "Example forum", "ВНЖ"); err != nil {
		t.Fatal(err)
	}
	if err := store.Describe("forum-cases", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.Describe("nothing", "x", ""); err != nil {
		t.Fatal(err)
	}
	reopened, _ := Open(path)
	if feed, _ := reopened.Get("forum-cases"); feed.ChatTitle != "Example forum" || feed.ThreadTitle != "ВНЖ" {
		t.Errorf("the titles are %q / %q", feed.ChatTitle, feed.ThreadTitle)
	}
	if err := store.Describe("forum-cases", "renamed", ""); err != nil {
		t.Fatal(err)
	}
	if feed, _ := store.Get("forum-cases"); feed.ChatTitle != "renamed" || feed.ThreadTitle != "ВНЖ" {
		t.Errorf("a partial description: %q / %q", feed.ChatTitle, feed.ThreadTitle)
	}
}

func TestListDeleteRename(t *testing.T) {
	store, path, _ := openTemp(t)
	for _, name := range []string{"b", "a"} {
		feed := spec()
		feed.Name = name
		if _, _, err := store.Create(feed); err != nil {
			t.Fatal(err)
		}
	}

	if list := store.List(); len(list) != 2 || list[0].Name != "a" {
		t.Errorf("List = %+v", list)
	}

	if err := store.Rename("100200300", "999"); err != nil {
		t.Fatal(err)
	}
	if err := store.Rename("nobody", "x"); err != nil {
		t.Fatal(err)
	}
	if feed, _ := store.Get("a"); feed.Account != "999" {
		t.Errorf("the feed's account is %q", feed.Account)
	}

	if err := store.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("a"); err == nil {
		t.Error("a feed was deleted twice")
	}
	if _, ok := store.Get("a"); ok {
		t.Error("the deleted feed is still there")
	}

	// A file that cannot be written keeps the feeds as they were.
	store.path = filepath.Join(t.TempDir(), "missing", FileName)
	if err := store.Delete("b"); err == nil {
		t.Error("a delete that could not be saved succeeded")
	}
	if _, ok := store.Get("b"); !ok {
		t.Error("a delete that was not saved took effect")
	}
	if _, err := store.Lease("b", "x", time.Minute); err == nil {
		t.Error("a lease that could not be saved succeeded")
	}
	if feed, _ := store.Get("b"); feed.Holder != "" {
		t.Error("a lease that was not saved took effect")
	}
	if err := store.Rename("999", "1"); err == nil {
		t.Error("a rename that could not be saved succeeded")
	}
	other := spec()
	other.Name = "c"
	if _, _, err := store.Create(other); err == nil {
		t.Error("a create that could not be saved succeeded")
	}
	_ = path
}

func TestOpenRefusesABrokenFile(t *testing.T) {
	for name, content := range map[string]string{"not json": "{", "a bad name": `[{"name":"Bad"}]`} {
		path := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err == nil {
			t.Errorf("%s was opened", name)
		}
	}
	if _, err := Open(t.TempDir()); err == nil {
		t.Error("a directory was opened as a feeds file")
	}
}

func TestBoundedSpec(t *testing.T) {
	end := time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
	spec := Spec{End: &end}
	if !spec.Before(end.Add(-time.Second)) || spec.Before(end) || !(Spec{}).Before(end) {
		t.Error("the end bound is wrong")
	}
	other := end
	if !spec.same(Spec{End: &other}) || spec.same(Spec{}) {
		t.Error("ends are compared wrong")
	}
}
