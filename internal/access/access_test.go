package access

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An account that moves under its user identifier takes its rules along; when the user
// had rules already, each chat keeps the wider mode.
func TestRename(t *testing.T) {
	store, path := openTemp(t)
	from, to := AccountOwner("global"), AccountOwner("100200300")

	if err := store.Rename(from, to); err != nil {
		t.Fatalf("renaming nothing: %v", err)
	}

	for chat, mode := range map[int64]Mode{group: Read, person: Write} {
		if _, err := store.Set(from, chat, mode, "t"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Set(to, group, Write, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Set(to, person, Read, ""); err != nil {
		t.Fatal(err)
	}

	if err := store.Rename(from, to); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if store.Mode(to, group) != Write || store.Mode(to, person) != Write {
		t.Error("the merge did not keep the wider modes")
	}
	if len(store.Rules(from)) != 0 {
		t.Error("the old owner kept its rules")
	}

	reopened, err := Open(path)
	if err != nil || reopened.Mode(to, person) != Write {
		t.Errorf("the move was not saved: %v", err)
	}

	// A failed write leaves both owners as they were.
	if _, err := store.Set(from, another, Read, ""); err != nil {
		t.Fatal(err)
	}
	store.path = filepath.Join(t.TempDir(), "missing", FileName)
	if err := store.Rename(from, to); err == nil {
		t.Fatal("a rename into a missing directory succeeded")
	}
	if store.Mode(from, another) != Read || store.Mode(to, another) != None {
		t.Error("a rename that was not saved is enforced")
	}
}

// Describe keeps the titles and kinds current for every owner, writes only on a change,
// and never touches a mode.
func TestDescribe(t *testing.T) {
	store, path := openTemp(t)
	if _, err := store.Set(AccountOwner("1"), group, Write, "old title"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Set(BotOwner(5), group, Read, ""); err != nil {
		t.Fatal(err)
	}

	if err := store.Describe([]Chat{{ID: group, Title: "Armenia | Chat", Kind: "group"}, {ID: person, Title: "nobody"}}); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	for _, owner := range []Owner{AccountOwner("1"), BotOwner(5)} {
		rules := store.Rules(owner)
		if len(rules) != 1 || rules[0].Title != "Armenia | Chat" || rules[0].Kind != "group" {
			t.Errorf("%s: %+v", owner, rules)
		}
	}
	if store.Mode(AccountOwner("1"), group) != Write || store.Mode(BotOwner(5), group) != Read {
		t.Error("describing changed a mode")
	}
	if reopened, err := Open(path); err != nil || reopened.Rules(BotOwner(5))[0].Kind != "group" {
		t.Errorf("the description was not saved: %v", err)
	}

	// Nothing new is nothing written, even where the file cannot be written.
	store.path = filepath.Join(t.TempDir(), "missing", FileName)
	if err := store.Describe([]Chat{{ID: group, Title: "Armenia | Chat", Kind: "group"}}); err != nil {
		t.Errorf("an unchanged description wrote: %v", err)
	}
	if err := store.Describe([]Chat{{ID: group, Title: "renamed"}}); err == nil {
		t.Error("a description into a missing directory succeeded")
	}
	if store.Rules(AccountOwner("1"))[0].Title != "Armenia | Chat" {
		t.Error("a description that was not saved is shown")
	}
}

const (
	group   = -1001111111111
	person  = 42
	another = -1002222222222
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), FileName)
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return store, path
}

func TestAnEmptyStoreAllowsNothing(t *testing.T) {
	store, path := openTemp(t)

	if store.Allowed(AccountOwner("global"), Read, group) {
		t.Error("a chat with no rule is readable")
	}
	if len(store.Chats(BotOwner(1), Read)) != 0 {
		t.Error("an empty store lists chats")
	}
	// Nothing is written until something changes.
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("an empty store wrote a file: %v", err)
	}
}

// Write implies read, and nothing else implies anything.
func TestModes(t *testing.T) {
	store, _ := openTemp(t)
	owner := AccountOwner("global")

	if _, err := store.Set(owner, group, Read, "accounting"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := store.Set(owner, person, Write, "Anna"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	cases := []struct {
		chat int64
		mode Mode
		want bool
	}{
		{group, Read, true},
		{group, Write, false},
		{person, Read, true},
		{person, Write, true},
		{another, Read, false},
		{another, None, true},
	}
	for _, c := range cases {
		if got := store.Allowed(owner, c.mode, c.chat); got != c.want {
			t.Errorf("Allowed(%d, %s) = %v, want %v", c.chat, c.mode, got, c.want)
		}
	}

	if got := store.Chats(owner, Read); len(got) != 2 || got[0] != group {
		t.Errorf("readable chats are %v", got)
	}
	if got := store.Chats(owner, Write); len(got) != 1 || got[0] != person {
		t.Errorf("writable chats are %v", got)
	}
}

// Rules belong to their owner: an account's chats are not a bot's, nor another account's.
func TestOwnersAreSeparate(t *testing.T) {
	store, _ := openTemp(t)

	if _, err := store.Set(AccountOwner("global"), group, Write, ""); err != nil {
		t.Fatal(err)
	}

	for _, owner := range []Owner{AccountOwner("srb"), BotOwner(555)} {
		if store.Allowed(owner, Read, group) {
			t.Errorf("%s got the rights of another owner", owner)
		}
	}
}

func TestCheckSaysWhatToDo(t *testing.T) {
	store, _ := openTemp(t)
	owner := BotOwner(555)
	if _, err := store.Set(owner, group, Read, ""); err != nil {
		t.Fatal(err)
	}

	if err := store.Check(owner, Read, group); err != nil {
		t.Errorf("an allowed read was refused: %v", err)
	}

	err := store.Check(owner, Write, group)
	if err == nil || !strings.Contains(err.Error(), "read-only") || !strings.Contains(err.Error(), "bot 555") {
		t.Errorf("a write to a read-only chat: %v", err)
	}

	err = store.Check(owner, Read, another)
	if err == nil || !strings.Contains(err.Error(), "not allowed") || !strings.Contains(err.Error(), "page") {
		t.Errorf("a read of an unknown chat: %v", err)
	}
}

// Every change goes to disk before it applies, and a second process reading the file
// sees exactly what the first one enforces.
func TestChangesSurviveARestart(t *testing.T) {
	store, path := openTemp(t)
	at := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return at }

	before, err := store.Set(AccountOwner("global"), group, Read, "accounting")
	if err != nil || before != None {
		t.Fatalf("Set = (%v, %v)", before, err)
	}
	before, err = store.Set(AccountOwner("global"), group, Write, "")
	if err != nil || before != Read {
		t.Fatalf("raising the mode = (%v, %v)", before, err)
	}
	if _, err := store.Set(BotOwner(555), another, Read, "news"); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the file is not there: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v, want 0600", info.Mode().Perm())
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !reopened.Allowed(AccountOwner("global"), Write, group) || !reopened.Allowed(BotOwner(555), Read, another) {
		t.Error("the rules did not survive")
	}

	rules := reopened.Rules(AccountOwner("global"))
	if len(rules) != 1 || rules[0].Title != "accounting" || !rules[0].AddedAt.Equal(at) {
		t.Errorf("the rule came back as %+v", rules)
	}

	// No temporary files are left behind.
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("the directory holds %d entries", len(entries))
	}
}

func TestTakingAChatAway(t *testing.T) {
	store, _ := openTemp(t)
	owner := AccountOwner("global")
	if _, err := store.Set(owner, group, Write, ""); err != nil {
		t.Fatal(err)
	}

	before, err := store.Set(owner, group, None, "")
	if err != nil || before != Write {
		t.Fatalf("Set none = (%v, %v)", before, err)
	}
	if store.Allowed(owner, Read, group) {
		t.Error("the chat is still readable")
	}

	// Taking away what is not there is no change.
	if before, err := store.Set(owner, another, None, ""); err != nil || before != None {
		t.Errorf("removing nothing = (%v, %v)", before, err)
	}
}

func TestForget(t *testing.T) {
	store, path := openTemp(t)
	if _, err := store.Set(AccountOwner("srb"), group, Write, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Set(BotOwner(7), group, Read, ""); err != nil {
		t.Fatal(err)
	}

	if err := store.Forget(AccountOwner("srb")); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if err := store.Forget(BotOwner(7)); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if err := store.Forget(BotOwner(8)); err != nil {
		t.Fatalf("Forget of nothing: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Allowed(AccountOwner("srb"), Read, group) || reopened.Allowed(BotOwner(7), Read, group) {
		t.Error("forgotten rules came back")
	}
}

func TestSetRefusesNonsense(t *testing.T) {
	store, _ := openTemp(t)

	if _, err := store.Set(AccountOwner("a"), 0, Read, ""); err == nil {
		t.Error("chat 0 was accepted")
	}
	if _, err := store.Set(AccountOwner("a"), group, Mode(9), ""); err == nil {
		t.Error("mode 9 was accepted")
	}
}

// A file that cannot be written keeps the old rules in force, rather than enforcing what
// will be gone after a restart.
func TestAFailedWriteChangesNothing(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "missing", FileName))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Set(AccountOwner("global"), group, Read, ""); err == nil {
		t.Fatal("a write into a missing directory succeeded")
	}
	if store.Allowed(AccountOwner("global"), Read, group) {
		t.Error("a rule that was never saved is enforced")
	}

	if err := os.MkdirAll(filepath.Join(dir, "missing"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Set(AccountOwner("global"), group, Read, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "missing")); err != nil {
		t.Fatal(err)
	}
	if err := store.Forget(AccountOwner("global")); err == nil {
		t.Fatal("a forget into a missing directory succeeded")
	}
	if !store.Allowed(AccountOwner("global"), Read, group) {
		t.Error("a forget that was never saved is enforced")
	}
}

func TestOpenRefusesABrokenFile(t *testing.T) {
	cases := map[string]string{
		"not json":       "{",
		"a bad mode":     `{"accounts":{"global":[{"id":1,"mode":"admin"}]}}`,
		"a none rule":    `{"accounts":{"global":[{"id":1,"mode":"none"}]}}`,
		"a bot by name":  `{"bots":{"helper":[{"id":1,"mode":"read"}]}}`,
		"a mode number":  `{"accounts":{"global":[{"id":1,"mode":2}]}}`,
		"a list of junk": `[]`,
	}

	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), FileName)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(path); err == nil {
				t.Error("a broken file was taken for a valid one")
			}
		})
	}

	// A directory where the file should be cannot be read either.
	if _, err := Open(t.TempDir()); err == nil {
		t.Error("a directory was read as an access file")
	}
}

func TestOpenAcceptsAPartialFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"bots":{"555":[{"id":-100,"mode":"write"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !store.Allowed(BotOwner(555), Write, -100) {
		t.Error("the bot's rule was not read")
	}
	if _, err := store.Set(AccountOwner("global"), group, Read, ""); err != nil {
		t.Errorf("an account could not be added to a file without accounts: %v", err)
	}
}

func TestModeWords(t *testing.T) {
	for _, mode := range []Mode{None, Read, Write} {
		parsed, err := ParseMode(mode.String())
		if err != nil || parsed != mode {
			t.Errorf("%s read back as (%v, %v)", mode, parsed, err)
		}
	}
	if Mode(7).String() != "unknown" {
		t.Error("an unknown mode has a name")
	}
	if _, err := ParseMode("admin"); err == nil {
		t.Error("admin was taken for a mode")
	}
	if _, err := None.MarshalText(); err == nil {
		t.Error("none was stored as a rule")
	}
}

func TestOwnerNames(t *testing.T) {
	if got := AccountOwner("global").String(); got != `account "global"` {
		t.Errorf("an account is called %s", got)
	}
	if got := BotOwner(555).String(); got != "bot 555" {
		t.Errorf("a bot is called %s", got)
	}
}

func TestWriteFileAtomicIntoNowhere(t *testing.T) {
	if err := WriteFileAtomic(filepath.Join(t.TempDir(), "no", "such", "file"), []byte("x")); err == nil {
		t.Error("a file was written into a missing directory")
	}
}
