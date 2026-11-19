package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// Feeds are for agents that read chats on a schedule: a feed remembers where the reading
// stopped, so the next run goes on from there.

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
			"acknowledged message and its date; before the first acknowledgement of a feed made with start_min_id, "+
			"that message), the end of a bounded feed, the lease (holder and until when), caught_up and has_new. "+
			"caught_up is true only once a read reached the newest message and everything it handed over was "+
			"acknowledged, and false again as soon as a read finds newer messages; it is not refreshed between "+
			"reads, so it does NOT say that nothing new came since: has_new does. has_new says whether the chat, or "+
			"the thread, has a message after the cursor (or the start), from its newest message, at most a minute "+
			"old; a bounded feed that caught up has nothing new. It is left out when it cannot be had."),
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

		srv.AddTool(mcp.NewTool("telegram_feed_split",
			mcp.WithDescription("Split a feed into date slices that separate runs can read in parallel: the feed is "+
				"replaced by <feed>-1 to <feed>-N, N being one more than the dates. <feed>-1 goes on from the feed's "+
				"cursor and ends before at[0]; <feed>-i starts at at[i-2] and ends before at[i-1]; the last starts at "+
				"the last date and ends where the feed did (never, unless it was bounded). Refused while the feed is "+
				"leased, when a slice name is taken, and unless the dates grow strictly, come after where the feed "+
				"stands and before its end. Merge the slices back with telegram_feed_merge once they caught up."),
			mcp.WithString("feed", mcp.Required(), mcp.Description(feedHelp)),
			mcp.WithArray("at", mcp.Required(), mcp.Description("The dates to cut at (2006-01-02 or RFC 3339), "+
				"earliest first."), mcp.Items(map[string]any{"type": "string"})),
		), r.feedSplit)

		srv.AddTool(mcp.NewTool("telegram_feed_merge",
			mcp.WithDescription("Merge slices of one chat, or one thread, back into a single feed that goes on from the "+
				"newest of their cursors; the slices are deleted. Every slice has to be of the same account, chat and "+
				"thread, caught up (read to its end and acknowledged), and not leased; otherwise nothing changes."),
			mcp.WithArray("feeds", mcp.Required(), mcp.Description("The slices, at least two."),
				mcp.Items(map[string]any{"type": "string"})),
			mcp.WithString("name", mcp.Description("Name for the merged feed. Default: what the slices' names have in "+
				"common without the -N (forum-1 and forum-2 make forum). A name taken by a feed that is not one of the "+
				"slices is refused.")),
		), r.feedMerge)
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

// listedFeed is a feed as the list shows it: with whether anything new came, and how many
// messages are left to read when asked.
type listedFeed struct {
	feeds.Feed
	HasNew    *bool `json:"has_new,omitempty"`
	Remaining *int  `json:"remaining,omitempty"`
}

func (r *registry) feedList(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	// Counting asks Telegram for each feed, and a list asked by many runs every minute
	// would have the account wait out flood limits: it is done only when asked for.
	withRemaining := req.GetBool("with_remaining", false)
	list := r.opts.Feeds.List()
	latest := r.latestOf(ctx, list)
	out := make([]listedFeed, 0, len(list))
	for _, feed := range list {
		listed := listedFeed{Feed: feed}
		if newest, ok := latest[feed.Name]; ok {
			if fresh, known := hasNew(feed, newest); known {
				listed.HasNew = &fresh
			}
		}
		// A feed that starts after a message stands at that message until the first
		// acknowledgement moves it.
		listed.Served, listed.ServedAll, listed.CursorID = nil, false, feed.Position()
		if withRemaining {
			if count, ok := r.remainingOf(ctx, feed); ok {
				listed.Remaining = &count
			}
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

// latestTTL is how long the newest message of a chat or a thread is reused.
const latestTTL = time.Minute

// latestKey is a chat, or a thread of it, as one account sees it.
type latestKey struct {
	account string
	chatID  int64
	thread  int
}

type latestEntry struct {
	latest telegram.Latest
	at     time.Time
}

// latestCache keeps the newest messages for latestTTL.
type latestCache struct {
	mu      sync.Mutex
	entries map[latestKey]latestEntry
}

func (c *latestCache) get(key latestKey) (telegram.Latest, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || time.Since(entry.at) >= latestTTL {
		return telegram.Latest{}, false
	}
	return entry.latest, true
}

func (c *latestCache) put(key latestKey, latest telegram.Latest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[latestKey]latestEntry{}
	}
	for old, kept := range c.entries {
		if time.Since(kept.at) >= latestTTL {
			delete(c.entries, old)
		}
	}
	c.entries[key] = latestEntry{latest: latest, at: time.Now()}
}

// latestOf answers the newest message of what each feed reads, by feed name. It costs one
// request per account for the whole chats its feeds read (the top message of each dialog,
// messages.getPeerDialogs) and one per thread (a history page of one message), and either
// is reused for a minute, so a list asked every minute by several runs asks Telegram about
// once a minute. A feed whose account is gone, whose chat is no longer allowed, or whose
// chat or thread Telegram did not answer for is left out.
func (r *registry) latestOf(ctx context.Context, list []feeds.Feed) map[string]telegram.Latest {
	keyOf := func(feed feeds.Feed) latestKey {
		return latestKey{account: feed.Account, chatID: feed.ChatID, thread: feed.ThreadID}
	}

	// What is not in the cache is asked for: the chats of an account together, the
	// threads one by one.
	chats := map[string][]int64{}
	asked := map[latestKey]bool{}
	for _, feed := range list {
		key := keyOf(feed)
		if asked[key] {
			continue
		}
		if _, ok := r.latest.get(key); ok {
			continue
		}
		_, client, ok := r.opts.Accounts.Account(feed.Account)
		if !ok || r.opts.Rules.Check(access.AccountOwner(feed.Account), access.Read, feed.ChatID) != nil {
			continue
		}
		asked[key] = true
		if feed.ThreadID == 0 {
			chats[feed.Account] = append(chats[feed.Account], feed.ChatID)
			continue
		}
		if latest, err := client.ThreadLatest(ctx, feed.ChatID, feed.ThreadID); err == nil {
			r.latest.put(key, latest)
		}
	}
	for account, ids := range chats {
		_, client, _ := r.opts.Accounts.Account(account)
		found, err := client.LatestOf(ctx, ids)
		if err != nil {
			continue
		}
		for chatID, latest := range found {
			r.latest.put(latestKey{account: account, chatID: chatID}, latest)
		}
	}

	out := map[string]telegram.Latest{}
	for _, feed := range list {
		if r.opts.Rules.Check(access.AccountOwner(feed.Account), access.Read, feed.ChatID) != nil {
			continue
		}
		if latest, ok := r.latest.get(keyOf(feed)); ok {
			out[feed.Name] = latest
		}
	}
	return out
}

// hasNew says whether a feed has a message to read after its cursor, or after its start
// before the first acknowledgement, given the newest message of its chat or thread; the
// second answer says whether that can be told at all. A bounded feed that caught up has
// nothing new whatever comes later. One whose newest message is past its end cannot be
// told without reading: the messages after the cursor may all be past the end as well.
func hasNew(feed feeds.Feed, newest telegram.Latest) (bool, bool) {
	if feed.End != nil && feed.CaughtUp {
		return false, true
	}
	if newest.ID == 0 {
		// Nothing in the chat or the thread at all.
		return false, true
	}

	var fresh bool
	switch {
	case feed.Position() > 0:
		fresh = newest.ID > feed.Position()
	case feed.StartDate != nil:
		if newest.Date.IsZero() {
			return false, false
		}
		fresh = !newest.Date.Before(*feed.StartDate)
	default:
		return false, false
	}

	if fresh && feed.End != nil {
		if newest.Date.IsZero() || !feed.Before(newest.Date) {
			return false, false
		}
	}
	return fresh, true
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

// stringsArg reads a list of strings. A single string is taken as a list of one, and its
// commas split it, since a client may well send "2025-04-01,2025-07-01".
func stringsArg(req mcp.CallToolRequest, field string) ([]string, error) {
	var raw []any
	switch value := req.GetArguments()[field].(type) {
	case nil:
		return nil, fmt.Errorf("%s is required", field)
	case []any:
		raw = value
	case string:
		for _, part := range strings.Split(value, ",") {
			raw = append(raw, part)
		}
	default:
		return nil, fmt.Errorf("%s must be a list of strings, got %T", field, value)
	}

	list := make([]string, 0, len(raw))
	for i, item := range raw {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s[%d] must be a string, got %T", field, i, item)
		}
		if text = strings.TrimSpace(text); text != "" {
			list = append(list, text)
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%s is empty", field)
	}
	return list, nil
}

// feedSplit cuts a feed into date slices.
func (r *registry) feedSplit(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := req.RequireString("feed")
	if err != nil {
		return toolError(err), nil
	}
	name = strings.TrimSpace(name)
	raw, err := stringsArg(req, "at")
	if err != nil {
		return toolError(err), nil
	}
	at := make([]time.Time, 0, len(raw))
	for _, text := range raw {
		moment, err := dateArg("at", text)
		if err != nil {
			return toolError(err), nil
		}
		at = append(at, moment)
	}

	feed, ok := r.opts.Feeds.Get(name)
	if !ok {
		return toolError(fmt.Errorf("there is no feed %q: telegram_feed_list lists them", name)), nil
	}
	// A feed that stands at a message without its date (one made with start_min_id, before
	// its first acknowledgement) is checked against that message's date when it can be had.
	var from *time.Time
	if position := feed.Position(); position > 0 && (feed.CursorID == 0 || feed.CursorDate == nil) {
		from = r.messageDate(ctx, feed, position)
	}

	slices, err := r.opts.Feeds.Split(name, at, from)
	if err != nil {
		return toolError(err), nil
	}
	for i := range slices {
		slices[i].Served, slices[i].ServedAll = nil, false
	}
	return jsonResult(struct {
		Split string       `json:"split"`
		Feeds []feeds.Feed `json:"feeds"`
	}{Split: name, Feeds: slices})
}

// messageDate finds when a message of a feed's chat was written, or nil when it cannot.
func (r *registry) messageDate(ctx context.Context, feed feeds.Feed, id int) *time.Time {
	_, client, ok := r.opts.Accounts.Account(feed.Account)
	if !ok || r.opts.Rules.Check(access.AccountOwner(feed.Account), access.Read, feed.ChatID) != nil {
		return nil
	}
	messages, err := client.MessagesByID(ctx, feed.ChatID, []int{id})
	if err != nil {
		return nil
	}
	for _, message := range messages {
		if message.ID == id && !message.Date.IsZero() {
			date := message.Date
			return &date
		}
	}
	return nil
}

// feedMerge puts caught-up slices back together.
func (r *registry) feedMerge(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	names, err := stringsArg(req, "feeds")
	if err != nil {
		return toolError(err), nil
	}
	feed, err := r.opts.Feeds.Merge(names, req.GetString("name", ""))
	if err != nil {
		return toolError(err), nil
	}
	feed.Served, feed.ServedAll = nil, false
	return jsonResult(struct {
		Merged []string   `json:"merged"`
		Feed   feeds.Feed `json:"feed"`
	}{Merged: names, Feed: feed})
}
