// Package notes keeps journals of records that agents write for each other: one agent
// reads a chat and writes down what it found, another reads only what was written down.
//
// A collection is a file of JSON lines, appended to and never rewritten. Every record gets
// a sequence number that only grows, so a reader that remembers the last number it saw
// reads exactly what came after it. The records are local data, never sent to Telegram.
package notes

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Dir is where collections live inside the session directory.
const Dir = "notes"

// Limits. A record is a note, not a document; a collection is a journal, not an archive.
const (
	MaxItems         = 200
	MaxItemSize      = 8 << 10
	MaxReadLimit     = 500
	MaxCollectionLen = 50 << 20
)

// Fields the journal sets on every record; a record that sets them itself is overruled.
const (
	FieldSeq        = "seq"
	FieldCreatedAt  = "created_at"
	FieldSourceFeed = "source_feed"
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// ValidName checks a collection name.
func ValidName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("%q cannot name a collection: use up to 48 lowercase letters, digits and dashes", name)
	}
	return nil
}

// Collection says what a collection holds.
type Collection struct {
	Name          string     `json:"name"`
	Count         int        `json:"count"`
	LastSeq       int        `json:"last_seq"`
	LastCreatedAt *time.Time `json:"last_created_at,omitempty"`
	Size          int64      `json:"size_bytes"`
}

// Journal holds the collections of one server.
type Journal struct {
	dir string
	now func() time.Time

	mu    sync.Mutex
	stats map[string]*Collection
}

// Open prepares the journal. Collections are read when first used.
func Open(dir string) (*Journal, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", dir, err)
	}
	return &Journal{dir: dir, now: time.Now, stats: map[string]*Collection{}}, nil
}

func (j *Journal) path(name string) string { return filepath.Join(j.dir, name+".jsonl") }

// stat reads what a collection holds, once. Called with the lock held.
func (j *Journal) stat(name string) (*Collection, error) {
	if stats, ok := j.stats[name]; ok {
		return stats, nil
	}

	stats := &Collection{Name: name}
	err := j.scan(name, func(record map[string]any, size int) bool {
		stats.Count++
		stats.Size += int64(size)
		if seq, ok := seqOf(record); ok && seq > stats.LastSeq {
			stats.LastSeq = seq
		}
		if at, ok := record[FieldCreatedAt].(string); ok {
			if parsed, err := time.Parse(time.RFC3339Nano, at); err == nil {
				stats.LastCreatedAt = &parsed
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	j.stats[name] = stats
	return stats, nil
}

// scan reads a collection record by record until visit says stop. A collection that does
// not exist is an empty one.
func (j *Journal) scan(name string, visit func(record map[string]any, size int) bool) error {
	file, err := os.Open(j.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading collection %s: %w", name, err)
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64<<10)
	for line := 1; ; line++ {
		raw, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(raw)) > 0 {
			var record map[string]any
			if jsonErr := json.Unmarshal(raw, &record); jsonErr != nil {
				return fmt.Errorf("collection %s, line %d is not a record: %w", name, line, jsonErr)
			}
			if !visit(record, len(raw)) {
				return nil
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading collection %s: %w", name, err)
		}
	}
}

func seqOf(record map[string]any) (int, bool) {
	seq, ok := record[FieldSeq].(float64)
	return int(seq), ok
}

// Append adds records to a collection and answers the sequence numbers they got.
func (j *Journal) Append(name string, items []map[string]any, sourceFeed string) (first, last int, err error) {
	if err := ValidName(name); err != nil {
		return 0, 0, err
	}
	if len(items) == 0 {
		return 0, 0, errors.New("items is empty: nothing to append")
	}
	if len(items) > MaxItems {
		return 0, 0, fmt.Errorf("at most %d items go in one call, got %d: append them in several", MaxItems, len(items))
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	stats, err := j.stat(name)
	if err != nil {
		return 0, 0, err
	}

	now := j.now().UTC()
	var buffer bytes.Buffer
	for i, item := range items {
		check, err := json.Marshal(item)
		if err != nil {
			return 0, 0, fmt.Errorf("items[%d] is not JSON: %w", i, err)
		}
		if len(check) > MaxItemSize {
			return 0, 0, fmt.Errorf("items[%d] is %d bytes, more than the %d a note may take", i, len(check), MaxItemSize)
		}

		record := make(map[string]any, len(item)+3)
		for key, value := range item {
			record[key] = value
		}
		record[FieldSeq] = stats.LastSeq + i + 1
		record[FieldCreatedAt] = now.Format(time.RFC3339Nano)
		if sourceFeed != "" {
			record[FieldSourceFeed] = sourceFeed
		} else {
			delete(record, FieldSourceFeed)
		}

		line, err := json.Marshal(record)
		if err != nil {
			return 0, 0, fmt.Errorf("items[%d]: %w", i, err)
		}
		buffer.Write(line)
		buffer.WriteByte('\n')
	}

	if stats.Size+int64(buffer.Len()) > MaxCollectionLen {
		return 0, 0, fmt.Errorf("collection %s would grow past %d MB: start another collection, or clear this one "+
			"on the server's page", name, MaxCollectionLen>>20)
	}

	file, err := os.OpenFile(j.path(name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, 0, fmt.Errorf("writing collection %s: %w", name, err)
	}
	if _, err := file.Write(buffer.Bytes()); err != nil {
		file.Close()
		// What made it to disk is unknown now; the next use reads the file again.
		delete(j.stats, name)
		return 0, 0, fmt.Errorf("writing collection %s: %w", name, err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		delete(j.stats, name)
		return 0, 0, fmt.Errorf("writing collection %s: %w", name, err)
	}
	if err := file.Close(); err != nil {
		delete(j.stats, name)
		return 0, 0, fmt.Errorf("writing collection %s: %w", name, err)
	}

	first = stats.LastSeq + 1
	stats.LastSeq += len(items)
	stats.Count += len(items)
	stats.Size += int64(buffer.Len())
	stats.LastCreatedAt = &now
	return first, stats.LastSeq, nil
}

// Page is a read of a collection.
type Page struct {
	Items   []map[string]any `json:"items"`
	LastSeq int              `json:"last_seq"`
	HasMore bool             `json:"has_more"`
}

// Read answers records after a sequence number, in order, that match the filter: each
// field of the filter equal to the record's top-level field of the same name. LastSeq is
// the sequence number to pass as after next time: the last record returned, or the point
// the read started from when nothing matched.
func (j *Journal) Read(name string, after, limit int, filter map[string]any) (Page, error) {
	if err := ValidName(name); err != nil {
		return Page{}, err
	}
	if limit <= 0 || limit > MaxReadLimit {
		limit = MaxReadLimit
	}

	wanted := map[string]string{}
	for key, value := range filter {
		raw, err := json.Marshal(value)
		if err != nil {
			return Page{}, fmt.Errorf("filter.%s is not JSON: %w", key, err)
		}
		wanted[key] = string(raw)
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	page := Page{Items: []map[string]any{}, LastSeq: after}
	err := j.scan(name, func(record map[string]any, _ int) bool {
		seq, _ := seqOf(record)
		if seq <= after {
			return true
		}
		for key, want := range wanted {
			raw, err := json.Marshal(record[key])
			if err != nil || string(raw) != want {
				return true
			}
		}
		if len(page.Items) == limit {
			page.HasMore = true
			return false
		}
		page.Items = append(page.Items, record)
		page.LastSeq = seq
		return true
	})
	return page, err
}

// Collections lists every collection with what it holds.
func (j *Journal) Collections() ([]Collection, error) {
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", j.dir, err)
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	var list []Collection
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".jsonl")
		if !ok || entry.IsDir() || ValidName(name) != nil {
			continue
		}
		stats, err := j.stat(name)
		if err != nil {
			return nil, err
		}
		list = append(list, *stats)
	}
	sort.Slice(list, func(a, b int) bool { return list[a].Name < list[b].Name })
	return list, nil
}

// Clear deletes a collection. Its sequence numbers start over.
func (j *Journal) Clear(name string) error {
	if err := ValidName(name); err != nil {
		return err
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	if err := os.Remove(j.path(name)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("there is no collection %q", name)
		}
		return fmt.Errorf("clearing collection %s: %w", name, err)
	}
	delete(j.stats, name)
	return nil
}
