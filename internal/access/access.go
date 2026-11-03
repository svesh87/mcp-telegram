// Package access decides which chats each account and each bot may read and write.
//
// The decision lives in one file next to the sessions, and the only thing that changes it
// is the server's own web page, which only the owner can open. Callers of the MCP tools
// never hold Telegram credentials, and nothing a tool is given can widen what is allowed:
// the tools ask this package, and this package answers from the file.
package access

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// FileName is the name of the access file inside the session directory.
const FileName = "access.json"

// Mode is how far a rule lets an account or a bot into a chat.
type Mode int

// Modes. None is the absence of a rule, and exists so the page can say "take this away" in
// the same breath as "allow this".
const (
	None Mode = iota
	Read
	Write
)

func (m Mode) String() string {
	switch m {
	case None:
		return "none"
	case Read:
		return "read"
	case Write:
		return "write"
	default:
		return "unknown"
	}
}

// ParseMode reads a mode as the page and the file spell it.
func ParseMode(raw string) (Mode, error) {
	switch raw {
	case "none", "":
		return None, nil
	case "read":
		return Read, nil
	case "write":
		return Write, nil
	default:
		return None, fmt.Errorf("%q is not an access mode: use none, read or write", raw)
	}
}

// MarshalText writes the mode as a word, so the file stays readable by a person.
func (m Mode) MarshalText() ([]byte, error) {
	if m != Read && m != Write {
		return nil, fmt.Errorf("mode %d cannot be stored: only read and write are rules", int(m))
	}
	return []byte(m.String()), nil
}

// UnmarshalText reads the mode back. A stored rule is read or write; "none" is not a rule.
func (m *Mode) UnmarshalText(raw []byte) error {
	mode, err := ParseMode(string(raw))
	if err != nil {
		return err
	}
	if mode == None {
		return errors.New("a stored rule has to be read or write")
	}
	*m = mode
	return nil
}

// Kind separates the two ways this server acts. Rights are held per account and per bot,
// because they are different actors with different reach: a bot sees only what it was
// added to, an account sees everything its person does.
type Kind int

// Kinds of owner.
const (
	Account Kind = iota
	Bot
)

// Owner is whoever a rule belongs to: an account by its short name, or a bot by its
// numeric identifier. A bot's username is for showing and addressing only; the identifier
// is what never changes.
type Owner struct {
	Kind Kind
	Name string
	ID   int64
}

// AccountOwner names an account.
func AccountOwner(name string) Owner { return Owner{Kind: Account, Name: name} }

// BotOwner names a bot.
func BotOwner(id int64) Owner { return Owner{Kind: Bot, ID: id} }

func (o Owner) String() string {
	if o.Kind == Bot {
		return fmt.Sprintf("bot %d", o.ID)
	}
	return fmt.Sprintf("account %q", o.Name)
}

// Rule is one chat an owner may reach.
//
// Only the identifier decides anything. The title and the kind are kept for showing only;
// a title is renamed by whoever owns the chat, and a rule that someone else could retarget
// by renaming their group would not be a rule. The kind is kept because the identifier
// alone cannot tell a supergroup from a channel.
type Rule struct {
	ID      int64     `json:"id"`
	Mode    Mode      `json:"mode"`
	Title   string    `json:"title,omitempty"`
	Kind    string    `json:"kind,omitempty"`
	AddedAt time.Time `json:"added_at"`
}

// Chat is what is known about a chat for showing it: its title and its kind.
type Chat struct {
	ID    int64
	Title string
	Kind  string
}

// Describe brings the titles and kinds of the rules up to date with chats as Telegram
// currently describes them, for every owner, and writes the file only when something
// changed. It decides nothing: modes stay as they are.
func (s *Store) Describe(chats []Chat) error {
	known := map[int64]Chat{}
	for _, chat := range chats {
		known[chat.ID] = chat
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	changed := false
	update := func(rules []Rule) {
		for i := range rules {
			chat, ok := known[rules[i].ID]
			if !ok {
				continue
			}
			if chat.Title != "" && rules[i].Title != chat.Title {
				rules[i].Title, changed = chat.Title, true
			}
			if chat.Kind != "" && rules[i].Kind != chat.Kind {
				rules[i].Kind, changed = chat.Kind, true
			}
		}
	}

	// The lists are copied before they are touched, so a failed write can put them back.
	accounts, bots := map[string][]Rule{}, map[string][]Rule{}
	for key, rules := range s.doc.Accounts {
		accounts[key] = rules
		copied := append([]Rule(nil), rules...)
		update(copied)
		s.doc.Accounts[key] = copied
	}
	for key, rules := range s.doc.Bots {
		bots[key] = rules
		copied := append([]Rule(nil), rules...)
		update(copied)
		s.doc.Bots[key] = copied
	}

	if !changed {
		return nil
	}
	if err := s.save(); err != nil {
		s.doc.Accounts, s.doc.Bots = accounts, bots
		return err
	}
	return nil
}

// document is the file as it sits on disk. Bot keys are decimal identifiers, because JSON
// object keys are strings.
type document struct {
	Accounts map[string][]Rule `json:"accounts"`
	Bots     map[string][]Rule `json:"bots"`
}

// Store holds the rules, answers questions about them, and writes every change through
// to the file before it takes effect.
//
// A change is visible to the very next tool call: the index is rebuilt under the same
// lock that guards reading it, so there is no restart and no moment where half a change
// applies.
type Store struct {
	path string
	now  func() time.Time

	mu    sync.RWMutex
	doc   document
	index map[Owner]map[int64]Mode
}

// Open reads the access file, or starts empty when there is none yet. An unreadable file
// stops the server rather than being taken for an empty one: an empty list after a typo
// would quietly take away everything, and a server should not guess about rights.
func Open(path string) (*Store, error) {
	store := &Store{path: path, now: time.Now}

	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("reading %s: %w", path, err)
	default:
		if err := json.Unmarshal(raw, &store.doc); err != nil {
			return nil, fmt.Errorf("%s is not a valid access file: %w", path, err)
		}
		for key := range store.doc.Bots {
			if _, err := strconv.ParseInt(key, 10, 64); err != nil {
				return nil, fmt.Errorf("%s: bot key %q is not a numeric identifier", path, key)
			}
		}
	}

	if store.doc.Accounts == nil {
		store.doc.Accounts = map[string][]Rule{}
	}
	if store.doc.Bots == nil {
		store.doc.Bots = map[string][]Rule{}
	}

	store.rebuild()
	return store, nil
}

// rebuild turns the document into the lookup the checks use. Called with the lock held.
func (s *Store) rebuild() {
	index := map[Owner]map[int64]Mode{}

	add := func(owner Owner, rules []Rule) {
		chats := map[int64]Mode{}
		for _, rule := range rules {
			if rule.Mode > chats[rule.ID] {
				chats[rule.ID] = rule.Mode
			}
		}
		index[owner] = chats
	}

	for name, rules := range s.doc.Accounts {
		add(AccountOwner(name), rules)
	}
	for key, rules := range s.doc.Bots {
		id, _ := strconv.ParseInt(key, 10, 64)
		add(BotOwner(id), rules)
	}

	s.index = index
}

// Mode answers how far an owner may go into a chat.
func (s *Store) Mode(owner Owner, chat int64) Mode {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.index[owner][chat]
}

// Allowed reports whether an owner may perform mode on a chat. Write implies read:
// writing blind to a chat is not a thing anyone wants.
func (s *Store) Allowed(owner Owner, mode Mode, chat int64) bool {
	return s.Mode(owner, chat) >= mode
}

// Check returns nil when the operation is allowed, and an error a caller can act on
// otherwise. A chat with no rule is refused explicitly rather than answered with an empty
// result, so nobody mistakes "not allowed" for "nothing there".
func (s *Store) Check(owner Owner, mode Mode, chat int64) error {
	have := s.Mode(owner, chat)
	if have >= mode {
		return nil
	}

	if have == Read {
		return fmt.Errorf("chat %d is read-only for %s: only the owner can allow writing to it, "+
			"on the server's page", chat, owner)
	}

	return fmt.Errorf("chat %d is not allowed for %s: only the owner can allow it, on the server's page",
		chat, owner)
}

// Chats lists the chats an owner may reach with at least mode, sorted, for answers that do
// not need Telegram.
func (s *Store) Chats(owner Owner, mode Mode) []int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()

	chats := make([]int64, 0, len(s.index[owner]))
	for chat, have := range s.index[owner] {
		if have >= mode {
			chats = append(chats, chat)
		}
	}
	sort.Slice(chats, func(i, j int) bool { return chats[i] < chats[j] })
	return chats
}

// Rules lists an owner's rules in the order they were added.
func (s *Store) Rules(owner Owner) []Rule {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rules := append([]Rule(nil), s.rulesOf(owner)...)
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].AddedAt.Before(rules[j].AddedAt) })
	return rules
}

// rulesOf and put read and replace an owner's list in the document. Called with the lock
// held.
func (s *Store) rulesOf(owner Owner) []Rule {
	if owner.Kind == Bot {
		return s.doc.Bots[strconv.FormatInt(owner.ID, 10)]
	}
	return s.doc.Accounts[owner.Name]
}

func (s *Store) put(owner Owner, rules []Rule) {
	list, key := s.doc.Accounts, owner.Name
	if owner.Kind == Bot {
		list, key = s.doc.Bots, strconv.FormatInt(owner.ID, 10)
	}

	if len(rules) == 0 {
		delete(list, key)
		return
	}
	list[key] = rules
}

// Set gives an owner mode on a chat, or takes the chat away with None, and answers what
// the mode was before so the change can be logged. The file is written before the change
// takes effect: a rule that is enforced but not saved would vanish on the next restart.
func (s *Store) Set(owner Owner, chat int64, mode Mode, title string) (Mode, error) {
	if chat == 0 {
		return None, errors.New("chat 0 is not a chat")
	}
	if mode != None && mode != Read && mode != Write {
		return None, fmt.Errorf("mode %d is not a mode", int(mode))
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rules := s.rulesOf(owner)
	previous := None
	next := make([]Rule, 0, len(rules)+1)
	found := false

	for _, rule := range rules {
		if rule.ID != chat {
			next = append(next, rule)
			continue
		}
		previous = rule.Mode
		if mode != None && !found {
			rule.Mode = mode
			if title != "" {
				rule.Title = title
			}
			next = append(next, rule)
			found = true
		}
	}

	if previous == mode {
		return previous, nil
	}

	if mode != None && !found {
		next = append(next, Rule{ID: chat, Mode: mode, Title: title, AddedAt: s.now().UTC()})
	}

	s.put(owner, next)
	if err := s.save(); err != nil {
		s.put(owner, rules)
		return previous, err
	}

	s.rebuild()
	return previous, nil
}

// Rename moves an owner's rules to another owner, for an account that moved from a
// temporary key to its user identifier. When the other owner has rules already, the two
// lists are merged and each chat keeps the wider of the two modes.
func (s *Store) Rename(from, to Owner) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	moving := s.rulesOf(from)
	if len(moving) == 0 || from == to {
		return nil
	}
	existing := s.rulesOf(to)

	merged := append([]Rule(nil), existing...)
	index := map[int64]int{}
	for i, rule := range merged {
		index[rule.ID] = i
	}
	for _, rule := range moving {
		if i, ok := index[rule.ID]; ok {
			if rule.Mode > merged[i].Mode {
				merged[i].Mode = rule.Mode
			}
			continue
		}
		index[rule.ID] = len(merged)
		merged = append(merged, rule)
	}

	s.put(to, merged)
	s.put(from, nil)
	if err := s.save(); err != nil {
		s.put(to, existing)
		s.put(from, moving)
		return err
	}

	s.rebuild()
	return nil
}

// Forget drops every rule of an owner, for an account that signed out or a bot that was
// removed. A later account under the same name starts with nothing.
func (s *Store) Forget(owner Owner) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	old := s.rulesOf(owner)
	if len(old) == 0 {
		return nil
	}

	s.put(owner, nil)
	if err := s.save(); err != nil {
		s.put(owner, old)
		return err
	}

	s.rebuild()
	return nil
}

// save writes the document next to the target and renames it into place, so a crash
// half way through leaves the old file rather than half a new one. Called with the lock
// held.
func (s *Store) save() error {
	raw, err := json.MarshalIndent(s.doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the access file: %w", err)
	}

	return WriteFileAtomic(s.path, append(raw, '\n'))
}

// WriteFileAtomic writes a file readable by its owner only, through a temporary file in
// the same directory and a rename. The bot token files go through here too: both are
// things a half-written copy of would be worse than the old one.
func WriteFileAtomic(path string, content []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}
	defer os.Remove(temp.Name())

	fail := func(err error) error {
		temp.Close()
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}

	// CreateTemp already makes it 0600; Chmod says so out loud, whatever the umask.
	if err := temp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := temp.Write(content); err != nil {
		return fail(err)
	}
	if err := temp.Sync(); err != nil {
		return fail(err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}

	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}

	return nil
}
