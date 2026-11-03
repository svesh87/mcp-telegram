package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/notes"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// Feeds and notes are for agents that work in stages on a schedule: one reads a chat and
// writes down what it found, another reads only what was written down. A feed remembers
// where the reading stopped; the notes are what was written down.

// Feed read limits.
const (
	feedDefaultLimit = 100
	feedMaxLimit     = 500
	leaseDefault     = 15 * time.Minute
	leaseMax         = 24 * time.Hour
)

const feedHelp = "The feed's name, as telegram_feed_create made it and telegram_feed_list lists it."

const holderHelp = "Who holds the lease, e.g. the name of the scheduled run. Runs that give the same holder " +
	"share a lease; omit to be \"anonymous\"."

const collectionHelp = "The collection's name: up to 48 lowercase letters, digits and dashes."

func (r *registry) registerFeeds(srv *server.MCPServer) {
	srv.AddTool(mcp.NewTool("telegram_feed_create",
		mcp.WithDescription("Create a feed: a cursor kept by this server over one chat, or one thread of it, read "+
			"forward from a start, up to an end when given. Creating the same feed again changes nothing; a name "+
			"taken by another chat, start or end is refused. The account has to be allowed to read the chat."),
		mcp.WithString("feed", mcp.Required(), mcp.Description("Name for the feed: up to 48 lowercase letters, digits and dashes.")),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp)),
		mcp.WithNumber("thread_id", mcp.Description(threadHelp)),
		mcp.WithString("start", mcp.Description("Start at this date (2006-01-02 or RFC 3339): the first message from it on.")),
		mcp.WithNumber("start_min_id", mcp.Description("Start after this message identifier, instead of a date.")),
		mcp.WithString("end", mcp.Description("End before this date (2006-01-02 or RFC 3339), which is not included: "+
			"the feed is one slice of the chat, and once read up to it stays caught up. Slices of one big topic "+
			"can then be read in parallel. Works with start or start_min_id.")),
	), r.feedCreate)

	srv.AddTool(mcp.NewTool("telegram_feed_list",
		mcp.WithDescription("List the feeds: account, chat and chat_title, thread and thread_title, the cursor (last "+
			"acknowledged message and its date), the end of a bounded feed, the lease (holder and until when), and caught_up: true only once a "+
			"read reached the newest message and everything it handed over was acknowledged, false again as soon "+
			"as a read finds newer messages."),
		mcp.WithBoolean("with_remaining", mcp.Description("Also give remaining per feed: how many messages are "+
			"after the cursor, or from the start, and before the end, counted from Telegram's history positions, at "+
			"most a minute old, left out when it cannot be counted. Costs up to three Telegram requests per feed, "+
			"so it is off unless asked; do not ask for it on every run.")),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.feedList)

	srv.AddTool(mcp.NewTool("telegram_feed_read",
		mcp.WithDescription("Read the next messages of a feed: the first `limit` after its cursor, oldest first. "+
			"Reading does NOT move the cursor: acknowledge with telegram_feed_ack what was dealt with. The read "+
			"takes a lease for the holder; a feed leased by another holder whose lease is alive is refused as "+
			"busy, so parallel runs take other feeds. A read cut short by Telegram answers incomplete with what "+
			"it got. The account's access to the chat is checked on every read. The answer names the chat "+
			"(chat_title) and the topic (thread_title), and in the compact format a reply to a message of an "+
			"earlier batch carries the start of that message as rq. A feed with an end never answers messages from "+
			"the end on: the read that reaches it answers has_more false and at_end true."),
		mcp.WithString("feed", mcp.Required(), mcp.Description(feedHelp)),
		mcp.WithNumber("limit", mcp.Description(fmt.Sprintf("How many messages, at most %d. Default %d.", feedMaxLimit, feedDefaultLimit))),
		mcp.WithNumber("lease_minutes", mcp.Description("How long the lease lasts. Default 15.")),
		mcp.WithString("holder", mcp.Description(holderHelp)),
		mcp.WithString("format", mcp.Description(formatHelp+" Default \"compact\". Either way a batch stops "+
			"before max_bytes (40 KB unless asked for less), with has_more and last_id saying where it stopped.")),
		mcp.WithNumber("max_bytes", mcp.Description(maxBytesHelp+" Default 40960.")),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.feedRead)

	srv.AddTool(mcp.NewTool("telegram_feed_ack",
		mcp.WithDescription("Move a feed's cursor up to a message, which ends the lease: the next read starts after "+
			"it. The cursor never moves back, and never past the last message the read handed to this holder."),
		mcp.WithString("feed", mcp.Required(), mcp.Description(feedHelp)),
		mcp.WithNumber("up_to_id", mcp.Required(), mcp.Description("The last message dealt with; usually last_id of the read.")),
		mcp.WithString("holder", mcp.Description(holderHelp)),
	), r.feedAck)

	srv.AddTool(mcp.NewTool("telegram_feed_release",
		mcp.WithDescription("End a feed's lease without moving the cursor: the next read gets the same messages again."),
		mcp.WithString("feed", mcp.Required(), mcp.Description(feedHelp)),
		mcp.WithString("holder", mcp.Description(holderHelp)),
	), r.feedRelease)

	if r.opts.AllowWrite {
		srv.AddTool(mcp.NewTool("telegram_feed_delete",
			mcp.WithDescription("Delete a feed and its cursor."),
			mcp.WithString("feed", mcp.Required(), mcp.Description(feedHelp)),
		), r.feedDelete)
	}
}

func (r *registry) registerNotes(srv *server.MCPServer) {
	srv.AddTool(mcp.NewTool("telegram_notes_read",
		mcp.WithDescription("Read records of a notes collection after a sequence number, in order, optionally only "+
			"those whose top-level fields equal a filter. Pass last_seq of the answer as after_seq next time. "+
			"Notes are this server's local data, not Telegram."),
		mcp.WithString("collection", mcp.Required(), mcp.Description(collectionHelp)),
		mcp.WithNumber("after_seq", mcp.Description("Only records after this sequence number. Default 0, from the start.")),
		mcp.WithNumber("limit", mcp.Description(fmt.Sprintf("How many records, at most %d.", notes.MaxReadLimit))),
		mcp.WithObject("filter", mcp.Description("Top-level fields the records must equal, e.g. {\"kind\": \"case\"}."),
			mcp.AdditionalProperties(true)),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.notesRead)

	srv.AddTool(mcp.NewTool("telegram_notes_collections",
		mcp.WithDescription("List the notes collections: how many records each holds, the last sequence number and "+
			"when the last record was written."),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.notesCollections)

	if r.opts.AllowWrite {
		srv.AddTool(mcp.NewTool("telegram_notes_append",
			mcp.WithDescription(fmt.Sprintf("Append records to a notes collection, which is made on first use. Each "+
				"record is a JSON object of at most %d KB, at most %d per call; the server adds seq (a number that "+
				"only grows), created_at, and source_feed when given. Records are never changed afterwards.",
				notes.MaxItemSize>>10, notes.MaxItems)),
			mcp.WithString("collection", mcp.Required(), mcp.Description(collectionHelp)),
			// The schema says objects outright: a client that follows it to the letter would
			// otherwise send strings, which an array without an items schema allows.
			mcp.WithArray("items", mcp.Required(), mcp.Description("The records, as JSON objects."),
				mcp.Items(map[string]any{"type": "object", "additionalProperties": true})),
			mcp.WithString("source_feed", mcp.Description("The feed the records came from, kept with each.")),
		), r.notesAppend)
	}
}

func (r *registry) feedCreate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := req.RequireString("feed")
	if err != nil {
		return toolError(err), nil
	}

	client, chatID, linked, err := r.target(ctx, req, access.Read)
	if err != nil {
		return toolError(err), nil
	}
	key, _, _ := r.opts.Accounts.Account(req.GetString("account", ""))

	thread, err := threadArg(req, 0)
	if err != nil {
		return toolError(err), nil
	}
	if thread == 0 {
		thread = linked
	}

	spec := feeds.Spec{Name: strings.TrimSpace(name), Account: key, ChatID: chatID, ThreadID: thread,
		StartMinID: req.GetInt("start_min_id", 0)}
	if raw := strings.TrimSpace(req.GetString("start", "")); raw != "" {
		at, err := dateArg("start", raw)
		if err != nil {
			return toolError(err), nil
		}
		spec.StartDate = &at
	}
	if raw := strings.TrimSpace(req.GetString("end", "")); raw != "" {
		at, err := dateArg("end", raw)
		if err != nil {
			return toolError(err), nil
		}
		spec.End = &at
	}

	feed, created, err := r.opts.Feeds.Create(spec)
	if err != nil {
		return toolError(err), nil
	}
	feed.ChatTitle, feed.ThreadTitle = r.describeFeed(ctx, client, feed)

	return jsonResult(struct {
		Created bool       `json:"created"`
		Feed    feeds.Feed `json:"feed"`
	}{Created: created, Feed: feed})
}

// dateArg reads a date as the history tool does.
func dateArg(field, raw string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if at, err := time.Parse(layout, raw); err == nil {
			return at.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%s %q is not a date: use 2006-01-02 or a full RFC 3339 timestamp", field, raw)
}

// listedFeed is a feed as the list shows it: with how many messages are left to read.
type listedFeed struct {
	feeds.Feed
	Remaining *int `json:"remaining,omitempty"`
}

func (r *registry) feedList(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	// Counting asks Telegram for each feed, and a list asked by many runs every minute
	// would have the account wait out flood limits: it is done only when asked for.
	withRemaining := req.GetBool("with_remaining", false)
	list := r.opts.Feeds.List()
	out := make([]listedFeed, 0, len(list))
	for _, feed := range list {
		feed.Served, feed.ServedAll = nil, false
		listed := listedFeed{Feed: feed}
		if !withRemaining {
			out = append(out, listed)
			continue
		}
		if count, ok := r.remainingOf(ctx, feed); ok {
			listed.Remaining = &count
		}
		out = append(out, listed)
	}
	return jsonResult(struct {
		Feeds []listedFeed `json:"feeds"`
	}{Feeds: out})
}

// countTTL is how long a count of what is left in a feed is reused.
const countTTL = time.Minute

// countKey is what a count was asked of, the dates as seconds so equal moments match.
type countKey struct {
	account       string
	chatID        int64
	thread, minID int
	since, before int64
}

type countEntry struct {
	count int
	at    time.Time
}

// countCache keeps counts for countTTL.
type countCache struct {
	mu      sync.Mutex
	entries map[countKey]countEntry
}

// remainingOf answers how many messages are after a feed's cursor, before its end when it
// has one: a few one-message history pages per feed, asked again only after countTTL or
// when the cursor moved.
// A count that cannot be had (the account gone or not allowed, Telegram failing) is left
// out rather than guessed.
func (r *registry) remainingOf(ctx context.Context, feed feeds.Feed) (int, bool) {
	_, client, ok := r.opts.Accounts.Account(feed.Account)
	if !ok || r.opts.Rules.Check(access.AccountOwner(feed.Account), access.Read, feed.ChatID) != nil {
		return 0, false
	}

	part := telegram.CountRange{ThreadID: feed.ThreadID, MinID: feed.CursorID}
	if part.MinID == 0 {
		part.MinID = feed.StartMinID
		if feed.StartDate != nil {
			part.Since = *feed.StartDate
		}
	}
	if feed.End != nil {
		part.Before = *feed.End
	}
	key := countKey{account: feed.Account, chatID: feed.ChatID, thread: part.ThreadID, minID: part.MinID}
	if !part.Since.IsZero() {
		key.since = part.Since.Unix()
	}
	if !part.Before.IsZero() {
		key.before = part.Before.Unix()
	}

	r.remaining.mu.Lock()
	entry, cached := r.remaining.entries[key]
	r.remaining.mu.Unlock()
	if cached && time.Since(entry.at) < countTTL {
		return entry.count, true
	}

	count, err := client.Count(ctx, feed.ChatID, part)
	if err != nil {
		return 0, false
	}

	r.remaining.mu.Lock()
	defer r.remaining.mu.Unlock()
	if r.remaining.entries == nil {
		r.remaining.entries = map[countKey]countEntry{}
	}
	// Counts of cursors long gone are dropped as they age, so the cache stays the size
	// of the feed list.
	for old, kept := range r.remaining.entries {
		if time.Since(kept.at) >= countTTL {
			delete(r.remaining.entries, old)
		}
	}
	r.remaining.entries[key] = countEntry{count: count, at: time.Now()}
	return count, true
}

// feedRead reads the next messages after a feed's cursor, under a lease, and records what
// it handed over so the acknowledgement cannot go past it.
func (r *registry) feedRead(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := req.RequireString("feed")
	if err != nil {
		return toolError(err), nil
	}
	feed, ok := r.opts.Feeds.Get(name)
	if !ok {
		return toolError(fmt.Errorf("there is no feed %q: telegram_feed_list lists them", name)), nil
	}

	limit := req.GetInt("limit", feedDefaultLimit)
	if limit <= 0 || limit > feedMaxLimit {
		return toolError(fmt.Errorf("limit must be between 1 and %d", feedMaxLimit)), nil
	}
	lease := time.Duration(req.GetInt("lease_minutes", 0)) * time.Minute
	if lease <= 0 {
		lease = leaseDefault
	}
	lease = min(lease, leaseMax)
	holder := strings.TrimSpace(req.GetString("holder", ""))
	format, err := formatArg(req, formatCompact)
	if err != nil {
		return toolError(err), nil
	}
	maxBytes, err := maxBytesArg(req, maxBatchBytes)
	if err != nil {
		return toolError(err), nil
	}

	// The rules can change between runs, so they are asked every time.
	_, client, ok := r.opts.Accounts.Account(feed.Account)
	if !ok {
		return toolError(fmt.Errorf("feed %s reads as account %s, which is not on this server any more", name, feed.Account)), nil
	}
	if err := r.opts.Rules.Check(access.AccountOwner(feed.Account), access.Read, feed.ChatID); err != nil {
		return toolError(err), nil
	}

	if feed, err = r.opts.Feeds.Lease(name, holder, lease); err != nil {
		return toolError(err), nil
	}

	opts := telegram.HistoryOptions{Limit: limit, ThreadID: feed.ThreadID, MinID: feed.CursorID}
	if opts.MinID == 0 {
		opts.MinID = feed.StartMinID
		if feed.StartDate != nil {
			opts.Since = *feed.StartDate
		}
	}

	page, err := client.Read(ctx, feed.ChatID, opts)
	var incomplete *telegram.Incomplete
	if err != nil && !errors.As(err, &incomplete) {
		// Nothing was handed over, so the lease would only keep others off for nothing.
		_, _ = r.opts.Feeds.Release(name, holder)
		return toolError(err), nil
	}

	// A bounded feed stops at its end: what is past it belongs to the next slice. The read
	// that reaches the end has nothing more to give, however much the chat has after it.
	atEnd := false
	for i, message := range page.Messages {
		if !feed.Before(message.Date) {
			page.Messages, atEnd = page.Messages[:i], true
			break
		}
	}

	// A batch never grows past the cap, whatever the limit: what does not fit is served
	// by the next read, since only what was handed over can be acknowledged.
	var quoted map[int]string
	if format == formatCompact && len(page.Messages) > 0 {
		quoted = quotes(ctx, client, feed.ChatID, page.Messages)
	}
	// max_bytes caps the whole answer, so the messages get what the envelope leaves.
	chatTitle, threadTitle := r.describeFeed(ctx, client, feed)
	out := feedBatch{
		Feed: name, ChatID: feed.ChatID, ChatTitle: chatTitle, ThreadID: feed.ThreadID, ThreadTitle: threadTitle,
		LastID: feed.ServedUpTo(), Cursor: feed.CursorID, LeaseUntil: feed.LeaseUntil, Holder: feed.Holder,
		Format: format, Messages: []any{},
	}
	if incomplete != nil {
		out.Incomplete, out.Reason = true, incomplete.Reason
	}
	shape, kept := shaped(page.Messages, format, feed.ThreadID, room(maxBytes, out), quoted)
	messages := page.Messages[:kept]
	hasMore := kept < len(page.Messages) || (!atEnd && (page.HasMore || incomplete != nil))

	served := make([]feeds.Served, 0, len(messages))
	for _, message := range messages {
		served = append(served, feeds.Served{ID: message.ID, Date: message.Date})
	}
	feed, err = r.opts.Feeds.Serve(name, holder, served, !hasMore)
	if err != nil {
		return toolError(err), nil
	}

	out.Count, out.HasMore, out.AtEnd, out.Messages = len(messages), hasMore, atEnd && !hasMore, shape
	out.LastID, out.Cursor, out.LeaseUntil, out.Holder = feed.ServedUpTo(), feed.CursorID, feed.LeaseUntil, feed.Holder
	if format == formatCompact {
		out.LinkBase, out.LinkThread = linkBase(messages)
	}
	return jsonResult(out)
}

// feedBatch is what a feed read answers.
type feedBatch struct {
	Feed        string `json:"feed"`
	ChatID      int64  `json:"chat_id"`
	ChatTitle   string `json:"chat_title,omitempty"`
	ThreadID    int    `json:"thread_id,omitempty"`
	ThreadTitle string `json:"thread_title,omitempty"`
	Count       int    `json:"count"`
	HasMore     bool   `json:"has_more"`
	// AtEnd says a bounded feed was read up to its end: there is nothing more to read.
	AtEnd      bool       `json:"at_end,omitempty"`
	LastID     int        `json:"last_id,omitempty"`
	Cursor     int        `json:"cursor_id"`
	LeaseUntil *time.Time `json:"lease_until"`
	Holder     string     `json:"holder"`
	Incomplete bool       `json:"incomplete,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Format     string     `json:"format"`
	LinkBase   string     `json:"link_base,omitempty"`
	LinkThread int        `json:"link_thread,omitempty"`
	Messages   any        `json:"messages"`
}

// describeFeed names what a feed reads: the chat's title from the account's dialogs, and
// the topic's title when it reads one, asked of Telegram once and remembered. Both are kept
// with the feed for the list; a name that cannot be found is left as it was.
func (r *registry) describeFeed(ctx context.Context, client Account, feed feeds.Feed) (string, string) {
	chatTitle, threadTitle := feed.ChatTitle, feed.ThreadTitle
	if chat, err := client.ChatInfo(ctx, feed.ChatID); err == nil && chat.Title != "" {
		chatTitle = chat.Title
	}
	if feed.ThreadID > 0 {
		if title, err := client.TopicTitle(ctx, feed.ChatID, feed.ThreadID); err == nil && title != "" {
			threadTitle = title
		}
	}
	_ = r.opts.Feeds.Describe(feed.Name, chatTitle, threadTitle)
	return chatTitle, threadTitle
}

func (r *registry) feedAck(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := req.RequireString("feed")
	if err != nil {
		return toolError(err), nil
	}
	upTo, err := req.RequireInt("up_to_id")
	if err != nil {
		return toolError(err), nil
	}

	feed, err := r.opts.Feeds.Ack(name, strings.TrimSpace(req.GetString("holder", "")), upTo)
	if err != nil {
		return toolError(err), nil
	}
	feed.Served, feed.ServedAll = nil, false
	return jsonResult(feed)
}

func (r *registry) feedRelease(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := req.RequireString("feed")
	if err != nil {
		return toolError(err), nil
	}

	feed, err := r.opts.Feeds.Release(name, strings.TrimSpace(req.GetString("holder", "")))
	if err != nil {
		return toolError(err), nil
	}
	return jsonResult(feed)
}

func (r *registry) feedDelete(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := req.RequireString("feed")
	if err != nil {
		return toolError(err), nil
	}
	if err := r.opts.Feeds.Delete(name); err != nil {
		return toolError(err), nil
	}
	return jsonResult(struct {
		Deleted string `json:"deleted"`
	}{Deleted: name})
}

func (r *registry) notesAppend(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	collection, err := req.RequireString("collection")
	if err != nil {
		return toolError(err), nil
	}

	raw, ok := req.GetArguments()["items"].([]any)
	if !ok {
		return toolError(errors.New("items must be a list of JSON objects")), nil
	}
	items := make([]map[string]any, 0, len(raw))
	for i, item := range raw {
		object, ok := item.(map[string]any)
		if text, isText := item.(string); isText {
			// A client that sent the object as JSON text is taken at its word.
			ok = json.Unmarshal([]byte(text), &object) == nil && object != nil
		}
		if !ok {
			return toolError(fmt.Errorf("items[%d] must be a JSON object, got %T", i, item)), nil
		}
		items = append(items, object)
	}

	first, last, err := r.opts.Notes.Append(collection, items, strings.TrimSpace(req.GetString("source_feed", "")))
	if err != nil {
		return toolError(err), nil
	}
	return jsonResult(struct {
		Collection string `json:"collection"`
		FirstSeq   int    `json:"first_seq"`
		LastSeq    int    `json:"last_seq"`
	}{Collection: collection, FirstSeq: first, LastSeq: last})
}

func (r *registry) notesRead(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	collection, err := req.RequireString("collection")
	if err != nil {
		return toolError(err), nil
	}

	var filter map[string]any
	if raw, ok := req.GetArguments()["filter"]; ok && raw != nil {
		if filter, ok = raw.(map[string]any); !ok {
			return toolError(errors.New("filter must be a JSON object")), nil
		}
	}

	page, err := r.opts.Notes.Read(collection, req.GetInt("after_seq", 0), req.GetInt("limit", 0), filter)
	if err != nil {
		return toolError(err), nil
	}
	return jsonResult(page)
}

func (r *registry) notesCollections(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	list, err := r.opts.Notes.Collections()
	if err != nil {
		return toolError(err), nil
	}
	if list == nil {
		list = []notes.Collection{}
	}
	return jsonResult(struct {
		Collections []notes.Collection `json:"collections"`
	}{Collections: list})
}
