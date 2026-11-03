package notes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Journal {
	t.Helper()
	journal, err := Open(filepath.Join(t.TempDir(), Dir))
	if err != nil {
		t.Fatal(err)
	}
	journal.now = func() time.Time { return time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC) }
	return journal
}

// Records get sequence numbers that only grow, and the journal's own fields win over the
// record's.
func TestAppendAndRead(t *testing.T) {
	journal := openTemp(t)

	first, last, err := journal.Append("srb-cases", []map[string]any{
		{"kind": "case", "text": "residence permit in 3 weeks"},
		{"kind": "tip", "seq": 999},
		{"kind": "case", "bank": "Raiffeisen"},
	}, "srb-feed")
	if err != nil || first != 1 || last != 3 {
		t.Fatalf("Append = (%d, %d, %v)", first, last, err)
	}
	if first, last, err := journal.Append("srb-cases", []map[string]any{{"kind": "case"}}, ""); err != nil || first != 4 || last != 4 {
		t.Fatalf("a second append = (%d, %d, %v)", first, last, err)
	}

	page, err := journal.Read("srb-cases", 0, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 4 || page.LastSeq != 4 || page.HasMore {
		t.Errorf("the read is %+v", page)
	}
	if page.Items[1][FieldSeq].(float64) != 2 || page.Items[0][FieldSourceFeed] != "srb-feed" || page.Items[3][FieldSourceFeed] != nil {
		t.Errorf("the journal's fields are %+v", page.Items)
	}

	// After a number, a limit, a filter: what a publisher reads.
	page, _ = journal.Read("srb-cases", 1, 1, map[string]any{"kind": "case"})
	if len(page.Items) != 1 || page.LastSeq != 3 || !page.HasMore {
		t.Errorf("a filtered read is %+v", page)
	}
	page, _ = journal.Read("srb-cases", 4, 10, nil)
	if len(page.Items) != 0 || page.LastSeq != 4 || page.HasMore {
		t.Errorf("a read past the end is %+v", page)
	}
	if page, _ := journal.Read("nothing-here", 0, 0, nil); len(page.Items) != 0 {
		t.Error("a missing collection has records")
	}

	// A journal opened again goes on where the last one stopped.
	again, err := Open(journal.dir)
	if err != nil {
		t.Fatal(err)
	}
	if first, _, err := again.Append("srb-cases", []map[string]any{{"kind": "case"}}, ""); err != nil || first != 5 {
		t.Errorf("after a restart the next number is %d (%v)", first, err)
	}

	info, err := os.Stat(journal.path("srb-cases"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the collection file: %v %v", info, err)
	}
}

func TestAppendRefusals(t *testing.T) {
	journal := openTemp(t)

	many := make([]map[string]any, MaxItems+1)
	for i := range many {
		many[i] = map[string]any{}
	}
	cases := map[string]struct {
		name  string
		items []map[string]any
	}{
		"a bad name":   {"Bad", []map[string]any{{}}},
		"no items":     {"x", nil},
		"too many":     {"x", many},
		"too big":      {"x", []map[string]any{{"text": strings.Repeat("a", MaxItemSize)}}},
		"not JSON":     {"x", []map[string]any{{"bad": func() {}}}},
		"not readable": {"x", []map[string]any{{"bad": make(chan int)}}},
	}
	for name, c := range cases {
		if _, _, err := journal.Append(c.name, c.items, ""); err == nil {
			t.Errorf("%s was appended", name)
		}
	}

	if _, err := journal.Read("Bad", 0, 0, nil); err == nil {
		t.Error("a bad name was read")
	}
	if _, err := journal.Read("x", 0, 0, map[string]any{"f": func() {}}); err == nil {
		t.Error("a filter that is not JSON was taken")
	}
}

// A collection does not grow without end.
func TestTheSizeCap(t *testing.T) {
	journal := openTemp(t)
	if _, _, err := journal.Append("big", []map[string]any{{"x": 1}}, ""); err != nil {
		t.Fatal(err)
	}
	journal.stats["big"].Size = MaxCollectionLen
	if _, _, err := journal.Append("big", []map[string]any{{"x": 1}}, ""); err == nil || !strings.Contains(err.Error(), "MB") {
		t.Errorf("a full collection: %v", err)
	}
}

func TestCollectionsAndClear(t *testing.T) {
	journal := openTemp(t)
	for _, name := range []string{"b", "a"} {
		if _, _, err := journal.Append(name, []map[string]any{{"x": 1}, {"x": 2}}, ""); err != nil {
			t.Fatal(err)
		}
	}
	// Strays in the directory are not collections.
	if err := os.WriteFile(filepath.Join(journal.dir, "README"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	fresh, _ := Open(journal.dir)
	list, err := fresh.Collections()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "a" || list[0].Count != 2 || list[0].LastSeq != 2 || list[0].LastCreatedAt == nil {
		t.Errorf("Collections = %+v", list)
	}

	if err := journal.Clear("a"); err != nil {
		t.Fatal(err)
	}
	if err := journal.Clear("a"); err == nil {
		t.Error("a collection was cleared twice")
	}
	if err := journal.Clear("Bad"); err == nil {
		t.Error("a bad name was cleared")
	}
	if first, _, _ := journal.Append("a", []map[string]any{{}}, ""); first != 1 {
		t.Errorf("a cleared collection starts at %d", first)
	}
}

func TestABrokenCollection(t *testing.T) {
	journal := openTemp(t)
	if err := os.WriteFile(journal.path("broken"), []byte("{\"seq\":1}\nnot json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Read("broken", 0, 0, nil); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("a broken line: %v", err)
	}
	if _, _, err := journal.Append("broken", []map[string]any{{}}, ""); err == nil {
		t.Error("a broken collection was appended to")
	}
	if _, err := journal.Collections(); err == nil {
		t.Error("a broken collection was listed")
	}

	if err := os.Mkdir(journal.path("dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Read("dir", 0, 0, nil); err == nil {
		t.Error("a directory was read as a collection")
	}

	if _, err := Open(filepath.Join(journal.path("broken"), "x")); err == nil {
		t.Error("a journal under a file was opened")
	}
}
