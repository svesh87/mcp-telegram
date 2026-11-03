// Package feeds keeps server-side cursors over chats: where a reader that comes back on a
// schedule stopped last time.
//
// A feed is one chat, or one thread of it, read forward from a starting point. Reading a
// feed does not move it: the reader takes a lease, gets the next messages after the cursor,
// works on them, and then acknowledges how far it got. Only the acknowledgement moves the
// cursor. A run that dies half way leaves the cursor where it was and the lease runs out,
// so the next run reads the same messages again instead of skipping them; and a lease that
// is alive keeps a second run off the feed, so two runs do not work on the same messages.
package feeds

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/svesh87/mcp-telegram/internal/access"
)

// FileName is the name of the feeds file inside the session directory.
const FileName = "feeds.json"

// namePattern is what a feed may be called.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// ValidName checks a feed name.
func ValidName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("%q cannot name a feed: use up to 48 lowercase letters, digits and dashes", name)
	}
	return nil
}

// AnonymousHolder holds the leases of readers that give no name.
const AnonymousHolder = "anonymous"

// Spec is what a feed reads.
type Spec struct {
	Name     string `json:"name"`
	Account  string `json:"account"`
	ChatID   int64  `json:"chat_id"`
	ThreadID int    `json:"thread_id,omitempty"`
	// StartDate and StartMinID say where the feed begins: the first message from the date
	// on, or the first message after the identifier.
	StartDate  *time.Time `json:"start_date,omitempty"`
	StartMinID int        `json:"start_min_id,omitempty"`
	// End, when set, bounds the feed: messages from that moment on are not its own. A
	// bounded feed is one slice of a chat, read alongside the feeds of the other slices;
	// once read up to the bound it stays caught up whatever is written later.
	End *time.Time `json:"end,omitempty"`
}

// same says whether two specs ask for the same feed.
func (s Spec) same(other Spec) bool {
	return s.Name == other.Name && s.Account == other.Account && s.ChatID == other.ChatID &&
		s.ThreadID == other.ThreadID && s.StartMinID == other.StartMinID &&
		sameTime(s.StartDate, other.StartDate) && sameTime(s.End, other.End)
}

// sameTime says whether two optional moments are both unset or equal.
func sameTime(a, b *time.Time) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}

// Before says whether a message of this date belongs to the feed, which it does unless
// the feed ends at or before it.
func (s Spec) Before(date time.Time) bool {
	return s.End == nil || date.Before(*s.End)
}

// Served is one message handed to the lease holder, kept so an acknowledgement can only
// go as far as what was actually read, and so the cursor can say when its message was.
type Served struct {
	ID   int       `json:"id"`
	Date time.Time `json:"date"`
}

// Feed is a feed and where it stands.
type Feed struct {
	Spec
	CreatedAt time.Time `json:"created_at"`

	// CursorID is the last message acknowledged, zero before the first acknowledgement.
	CursorID   int        `json:"cursor_id"`
	CursorDate *time.Time `json:"cursor_date,omitempty"`

	Holder     string     `json:"lease_holder,omitempty"`
	LeaseUntil *time.Time `json:"lease_until,omitempty"`
	Served     []Served   `json:"served,omitempty"`
	// ServedAll says the read that served the holder reached the newest message.
	ServedAll bool `json:"served_all,omitempty"`

	// CaughtUp says the cursor stands at the newest message: a read reached the end, and
	// everything it handed over was acknowledged; or a read found nothing after the cursor.
	// A read that finds newer messages makes it false again.
	CaughtUp   bool       `json:"caught_up"`
	LastReadAt *time.Time `json:"last_read_at,omitempty"`

	// ChatTitle and ThreadTitle name what the feed reads, for showing; they are refreshed
	// on every read.
	ChatTitle   string `json:"chat_title,omitempty"`
	ThreadTitle string `json:"thread_title,omitempty"`
}

// ServedUpTo is the last message handed to the lease holder.
func (f Feed) ServedUpTo() int {
	if len(f.Served) == 0 {
		return 0
	}
	return f.Served[len(f.Served)-1].ID
}

// Leased says whether a holder other than the given one has a live lease.
func (f Feed) leasedBy(holder string, now time.Time) bool {
	return f.Holder != "" && f.Holder != holder && f.LeaseUntil != nil && now.Before(*f.LeaseUntil)
}

// Store holds the feeds and writes every change to the file before it takes effect.
type Store struct {
	path string
	now  func() time.Time

	mu    sync.Mutex
	feeds map[string]*Feed
}

// Open reads the feeds file, or starts empty when there is none.
func Open(path string) (*Store, error) {
	store := &Store{path: path, now: time.Now, feeds: map[string]*Feed{}}

	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return store, nil
	case err != nil:
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}

	var list []*Feed
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s is not a valid feeds file: %w", path, err)
	}
	for _, feed := range list {
		if err := ValidName(feed.Name); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		store.feeds[feed.Name] = feed
	}
	return store, nil
}

// save writes every feed. Called with the lock held.
func (s *Store) save() error {
	list := make([]*Feed, 0, len(s.feeds))
	for _, feed := range s.feeds {
		list = append(list, feed)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })

	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the feeds: %w", err)
	}
	return access.WriteFileAtomic(s.path, append(raw, '\n'))
}

// change applies a change to one feed and saves it; a failed save puts the feed back.
// Called with the lock held.
func (s *Store) change(name string, apply func(feed *Feed) error) (Feed, error) {
	feed, ok := s.feeds[name]
	if !ok {
		return Feed{}, fmt.Errorf("there is no feed %q: telegram_feed_list lists them", name)
	}

	before := *feed
	before.Served = append([]Served(nil), feed.Served...)
	if err := apply(feed); err != nil {
		*feed = before
		return Feed{}, err
	}
	if err := s.save(); err != nil {
		*feed = before
		return Feed{}, err
	}
	return *feed, nil
}

// Create adds a feed, or answers the one there is when it was made with the same spec. A
// name already taken by another spec is refused: a reader that came back to its feed must
// not end up reading another chat under the same name.
func (s *Store) Create(spec Spec) (Feed, bool, error) {
	if err := ValidName(spec.Name); err != nil {
		return Feed{}, false, err
	}
	if spec.StartDate == nil && spec.StartMinID <= 0 {
		return Feed{}, false, errors.New("a feed needs a start: a date, or the identifier of the message after which it begins")
	}
	if spec.StartDate != nil && spec.StartMinID > 0 {
		return Feed{}, false, errors.New("a feed starts at a date or after a message, not both")
	}
	if spec.End != nil && spec.StartDate != nil && !spec.End.After(*spec.StartDate) {
		return Feed{}, false, errors.New("a feed has to end after it starts")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if existing, ok := s.feeds[spec.Name]; ok {
		if existing.Spec.same(spec) {
			return *existing, false, nil
		}
		return Feed{}, false, fmt.Errorf("feed %q already exists for another chat, start or end: pick another name, "+
			"or delete it first", spec.Name)
	}

	feed := &Feed{Spec: spec, CreatedAt: s.now().UTC()}
	s.feeds[spec.Name] = feed
	if err := s.save(); err != nil {
		delete(s.feeds, spec.Name)
		return Feed{}, false, err
	}
	return *feed, true, nil
}

// List answers every feed, by name.
func (s *Store) List() []Feed {
	s.mu.Lock()
	defer s.mu.Unlock()

	list := make([]Feed, 0, len(s.feeds))
	for _, feed := range s.feeds {
		list = append(list, *feed)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// Get finds one feed.
func (s *Store) Get(name string) (Feed, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	feed, ok := s.feeds[name]
	if !ok {
		return Feed{}, false
	}
	return *feed, true
}

func holderOf(holder string) string {
	if holder == "" {
		return AnonymousHolder
	}
	return holder
}

// Lease takes the feed for a holder for a while. A live lease of another holder refuses,
// so parallel runs go to other feeds; the same holder renews its own.
func (s *Store) Lease(name, holder string, length time.Duration) (Feed, error) {
	holder = holderOf(holder)

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.change(name, func(feed *Feed) error {
		now := s.now().UTC()
		if feed.leasedBy(holder, now) {
			return fmt.Errorf("feed %s is busy until %s (leased by %s): take another feed, or come back later",
				name, feed.LeaseUntil.Format(time.RFC3339), feed.Holder)
		}
		if feed.Holder != holder {
			feed.Served, feed.ServedAll = nil, false
		}
		until := now.Add(length)
		feed.Holder, feed.LeaseUntil = holder, &until
		return nil
	})
}

// Serve records what a read handed to the holder, and whether the read reached the newest
// message. A read that found messages after the cursor means the feed is behind until they
// are acknowledged; a read that found none at the end means it is caught up.
func (s *Store) Serve(name, holder string, served []Served, all bool) (Feed, error) {
	holder = holderOf(holder)

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.change(name, func(feed *Feed) error {
		if feed.Holder != holder {
			return fmt.Errorf("feed %s is no longer leased by %s", name, holder)
		}
		feed.Served = append([]Served(nil), served...)
		feed.ServedAll = all
		now := s.now().UTC()
		feed.LastReadAt = &now
		switch {
		case len(served) > 0:
			feed.CaughtUp = false
		case all:
			feed.CaughtUp = true
		}
		return nil
	})
}

// Describe keeps the titles of what a feed reads.
func (s *Store) Describe(name, chatTitle, threadTitle string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	feed, ok := s.feeds[name]
	if !ok || (feed.ChatTitle == chatTitle && feed.ThreadTitle == threadTitle) || (chatTitle == "" && threadTitle == "") {
		return nil
	}
	_, err := s.change(name, func(feed *Feed) error {
		if chatTitle != "" {
			feed.ChatTitle = chatTitle
		}
		if threadTitle != "" {
			feed.ThreadTitle = threadTitle
		}
		return nil
	})
	return err
}

// Ack moves the cursor up to a message and ends the lease. The cursor never goes back,
// and never past what was read: an acknowledgement of a message nobody was handed would
// skip messages nobody saw.
func (s *Store) Ack(name, holder string, upTo int) (Feed, error) {
	holder = holderOf(holder)

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.change(name, func(feed *Feed) error {
		if upTo <= feed.CursorID {
			// Already acknowledged: nothing to move, and nothing to refuse either, so a
			// repeated acknowledgement is harmless.
			feed.release()
			return nil
		}
		if feed.Holder != holder {
			if feed.Holder == "" {
				return fmt.Errorf("feed %s is not leased: read it with telegram_feed_read before acknowledging", name)
			}
			return fmt.Errorf("feed %s is leased by %s, not by %s", name, feed.Holder, holder)
		}
		if upTo > feed.ServedUpTo() {
			return fmt.Errorf("up_to_id %d is past the last message read from feed %s (%d)", upTo, name, feed.ServedUpTo())
		}

		feed.CursorID = upTo
		for _, served := range feed.Served {
			if served.ID <= upTo {
				date := served.Date
				feed.CursorDate = &date
			}
		}
		// Caught up only when the read reached the end and all of it was acknowledged.
		feed.CaughtUp = feed.ServedAll && upTo == feed.ServedUpTo()
		feed.release()
		return nil
	})
}

func (f *Feed) release() {
	f.Holder, f.LeaseUntil, f.Served, f.ServedAll = "", nil, nil, false
}

// Release ends a lease without moving the cursor. Releasing a lease that is not the
// holder's refuses; releasing a feed nobody holds is nothing.
func (s *Store) Release(name, holder string) (Feed, error) {
	holder = holderOf(holder)

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.change(name, func(feed *Feed) error {
		if feed.Holder != "" && feed.Holder != holder {
			return fmt.Errorf("feed %s is leased by %s, not by %s", name, feed.Holder, holder)
		}
		feed.release()
		return nil
	})
}

// Delete forgets a feed.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	feed, ok := s.feeds[name]
	if !ok {
		return fmt.Errorf("there is no feed %q", name)
	}
	delete(s.feeds, name)
	if err := s.save(); err != nil {
		s.feeds[name] = feed
		return err
	}
	return nil
}

// Rename moves the feeds of an account that moved to another key.
func (s *Store) Rename(from, to string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var moved []*Feed
	for _, feed := range s.feeds {
		if feed.Account == from {
			feed.Account = to
			moved = append(moved, feed)
		}
	}
	if len(moved) == 0 {
		return nil
	}
	if err := s.save(); err != nil {
		for _, feed := range moved {
			feed.Account = from
		}
		return err
	}
	return nil
}
