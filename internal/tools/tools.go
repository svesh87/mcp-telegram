// Package tools exposes the server's accounts and bots as MCP tools.
//
// Every tool that touches a chat checks the access rules first, and the rules are set by
// the owner on the server's own page. A caller holds no Telegram credentials and has no way
// to change the rules, so there is no way around this check: refusing here is refusing
// outright.
//
// Every tool names who it acts as: an account by its @username or user identifier, a bot
// by its @username.
// Nothing is guessed, not even with a single account, because guessing whose name to write
// in is exactly the mistake that cannot be taken back.
package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// Account is one account as the tools use it.
type Account interface {
	Account() telegram.Account
	Chats(ctx context.Context) ([]telegram.Chat, error)
	ChatInfo(ctx context.Context, chatID int64) (telegram.Chat, error)
	Read(ctx context.Context, chatID int64, opts telegram.HistoryOptions) (telegram.HistoryPage, error)
	Search(ctx context.Context, chatID int64, text string, limit, threadID int) ([]telegram.Message, error)
	Count(ctx context.Context, chatID int64, part telegram.CountRange) (int, error)
	LatestOf(ctx context.Context, chatIDs []int64) (map[int64]telegram.Latest, error)
	ThreadLatest(ctx context.Context, chatID int64, threadID int) (telegram.Latest, error)
	Topics(ctx context.Context, chatID int64) ([]telegram.Topic, error)
	Media(ctx context.Context, chatID int64, messageID int) (telegram.MediaContent, error)
	Raw(ctx context.Context, chatID int64, messageID int) (any, error)
	MessagesByID(ctx context.Context, chatID int64, ids []int) ([]telegram.Message, error)
	TopicTitle(ctx context.Context, chatID int64, topicID int) (string, error)
	ResolveChat(ctx context.Context, ref telegram.ChatRef) (telegram.Chat, error)
	Download(ctx context.Context, chatID int64, messageID int, dir string) (telegram.SavedFile, error)
	SendMessage(ctx context.Context, chatID int64, text string, replyTo int) (telegram.Sent, error)
	SendFile(ctx context.Context, chatID int64, file telegram.OutgoingFile, caption string) (telegram.Sent, error)
}

// Bot is one bot as the tools use it.
type Bot interface {
	Me(ctx context.Context) (telegram.Chat, error)
	ChatInfo(ctx context.Context, chatID int64) (telegram.Chat, error)
	Updates(ctx context.Context, offset, limit int) ([]telegram.Message, error)
	Download(ctx context.Context, fileID, dir string) (telegram.SavedFile, error)
	SendMessage(ctx context.Context, chatID int64, text string, replyTo int, opts telegram.TextOptions) (telegram.Sent, error)
	EditMessage(ctx context.Context, chatID int64, messageID int, text string, opts telegram.TextOptions) (telegram.Edited, error)
	PinMessage(ctx context.Context, chatID int64, messageID int, silent bool) error
	UnpinMessage(ctx context.Context, chatID int64, messageID int) error
	SendFile(ctx context.Context, chatID int64, file telegram.OutgoingFile, caption string) (telegram.Sent, error)
	SendAlbum(ctx context.Context, chatID int64, caption string, files []telegram.OutgoingFile) (telegram.Sent, error)
}

// AccountSet is the server's accounts, which the page adds and removes while it runs.
// Names are the keys accounts are filed under, the Telegram user identifiers; Account
// finds one by key, @username or username.
type AccountSet interface {
	Names() []string
	Account(ref string) (string, Account, bool)
}

// BotSet is the server's bots, likewise.
type BotSet interface {
	List() []telegram.Bot
	Bot(username string) (telegram.Bot, Bot, bool)
}

// Options is what the tools need to work.
type Options struct {
	Rules    *access.Store
	Accounts AccountSet
	Bots     BotSet
	// AllowWrite registers the writing tools. Off by default, and even on it cannot widen
	// the rules: a chat that is not allowed for writing is refused.
	AllowWrite bool
	// DownloadDir is where downloaded files land. Empty means the download tools are not
	// offered, because this server does not choose a place on disk on its own.
	DownloadDir string
	// ManageURL is the page where the owner adds accounts and bots and sets their rules,
	// for answers that send a caller there.
	ManageURL string
	// Feeds are the cursors agents keep on this server. Nil leaves their tools out.
	Feeds *feeds.Store
}

// registry carries the options into the handlers.
type registry struct {
	opts Options
	// remaining keeps recent message counts, and latest the newest messages of chats and
	// threads, so a feed list asked often does not ask Telegram as often.
	remaining countCache
	latest    latestCache
}

// Register adds the tools.
//
// Every tool is registered whether or not an account or a bot exists yet: they are added
// on the page while the server runs, and a list of tools that changed under an agent's
// feet would serve it worse than a tool that says there is nobody to act as.
func Register(srv *server.MCPServer, opts Options) error {
	if opts.Rules == nil {
		return errors.New("the access rules are required")
	}
	if opts.Accounts == nil || opts.Bots == nil {
		return errors.New("the accounts and the bots are required")
	}

	r := &registry{opts: opts}

	srv.AddTool(accessListsTool(), r.accessLists)
	r.registerUser(srv)
	r.registerMedia(srv)
	r.registerRaw(srv)
	r.registerBot(srv)
	if opts.Feeds != nil {
		r.registerFeeds(srv)
	}

	return nil
}

func accessListsTool() mcp.Tool {
	return mcp.NewTool("telegram_access_lists",
		mcp.WithDescription("Report what this server may do: its accounts and bots, which chats each of "+
			"them may read and write, and whether writing is enabled at all. Answers from the server's "+
			"own rules without calling Telegram, so it is the cheapest way to find out whether a chat is "+
			"reachable, and which account or bot to name, before trying."),
		mcp.WithReadOnlyHintAnnotation(true),
	)
}

// chatRef is one chat in an answer about the rules.
type chatRef struct {
	ID    int64  `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`
}

type ownerLists struct {
	Read  []chatRef `json:"read"`
	Write []chatRef `json:"write"`
}

// lists answers an owner's rules. Write implies read, so a writable chat is in both.
func (r *registry) lists(owner access.Owner) ownerLists {
	lists := ownerLists{Read: []chatRef{}, Write: []chatRef{}}
	for _, rule := range r.opts.Rules.Rules(owner) {
		// The kind kept with the rule is the one Telegram gave; the identifier alone cannot
		// tell a supergroup from a channel.
		kind := rule.Kind
		if kind == "" {
			kind = telegram.ChatKindOf(rule.ID)
		}
		ref := chatRef{ID: rule.ID, Kind: kind, Title: rule.Title}
		lists.Read = append(lists.Read, ref)
		if rule.Mode == access.Write {
			lists.Write = append(lists.Write, ref)
		}
	}
	return lists
}

// accessLists answers from the rules alone. A caller that knows what is allowed stops
// guessing chat identifiers, and a refusal stops looking like a fault.
func (r *registry) accessLists(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	type accountEntry struct {
		Account  string `json:"account"`
		ID       string `json:"id"`
		State    string `json:"state"`
		SignedIn string `json:"signed_in_as,omitempty"`
		Problem  string `json:"problem,omitempty"`
		ownerLists
	}
	type botEntry struct {
		Bot     string `json:"bot"`
		ID      int64  `json:"id"`
		Webhook string `json:"webhook,omitempty"`
		ownerLists
	}

	payload := struct {
		WriteEnabled bool           `json:"write_enabled"`
		DownloadDir  string         `json:"download_dir,omitempty"`
		ManageURL    string         `json:"manage_url,omitempty"`
		Accounts     []accountEntry `json:"accounts"`
		Bots         []botEntry     `json:"bots"`
	}{
		WriteEnabled: r.opts.AllowWrite,
		DownloadDir:  r.opts.DownloadDir,
		ManageURL:    r.opts.ManageURL,
		Accounts:     []accountEntry{},
		Bots:         []botEntry{},
	}

	for _, name := range r.opts.Accounts.Names() {
		_, client, ok := r.opts.Accounts.Account(name)
		if !ok {
			continue
		}
		state := client.Account()
		entry := accountEntry{
			Account:    state.Handle(name),
			ID:         name,
			State:      string(state.State),
			Problem:    state.Problem,
			ownerLists: r.lists(access.AccountOwner(name)),
		}
		if state.Name != "" {
			entry.SignedIn = state.Name
		}
		if state.Username != "" {
			entry.SignedIn = strings.TrimSpace(entry.SignedIn + " (@" + state.Username + ")")
		}
		payload.Accounts = append(payload.Accounts, entry)
	}

	for _, bot := range r.opts.Bots.List() {
		payload.Bots = append(payload.Bots, botEntry{
			Bot:        bot.Handle(),
			ID:         bot.ID,
			Webhook:    bot.Webhook,
			ownerLists: r.lists(access.BotOwner(bot.ID)),
		})
	}

	return jsonResult(payload)
}

// jsonResult answers v as JSON in a single text block. mcp.NewToolResultJSON would also
// attach v as structured content, and clients that show both get every answer twice: a
// batch then takes double the room and is cut off by the client's own limit. No tool here
// declares an output schema, so the text alone is the whole answer, and what max_bytes
// caps is exactly what is sent.
func jsonResult(v any) (*mcp.CallToolResult, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolError(fmt.Errorf("could not encode the answer: %w", err)), nil
	}
	return mcp.NewToolResultText(string(raw)), nil
}

// pageHint ends an answer that sends the caller to the owner.
func (r *registry) pageHint() string {
	if r.opts.ManageURL == "" {
		return "the owner adds them on the server's page"
	}
	return "the owner adds them at " + r.opts.ManageURL
}

// account reads the required account argument and answers the account's key with it.
func (r *registry) account(req mcp.CallToolRequest) (string, Account, error) {
	names := r.opts.Accounts.Names()
	if len(names) == 0 {
		return "", nil, errors.New("this server has no accounts yet: " + r.pageHint())
	}

	ref := strings.TrimSpace(req.GetString("account", ""))
	if ref == "" {
		return "", nil, fmt.Errorf("account is required: one of %s", r.accountLabels(names))
	}

	key, client, ok := r.opts.Accounts.Account(ref)
	if !ok {
		return "", nil, fmt.Errorf("there is no account %q: use one of %s", ref, r.accountLabels(names))
	}

	return key, client, nil
}

// accountLabels names the accounts as a caller may give them: @username (id).
func (r *registry) accountLabels(names []string) string {
	labels := make([]string, 0, len(names))
	for _, name := range names {
		label := name
		if _, client, ok := r.opts.Accounts.Account(name); ok {
			if handle := client.Account().Handle(name); handle != name {
				label = handle + " (" + name + ")"
			}
		}
		labels = append(labels, label)
	}
	return strings.Join(labels, ", ")
}

// bot reads the required bot argument.
func (r *registry) bot(req mcp.CallToolRequest) (telegram.Bot, Bot, error) {
	list := r.opts.Bots.List()
	if len(list) == 0 {
		return telegram.Bot{}, nil, errors.New("this server has no bots yet: " + r.pageHint())
	}

	handles := make([]string, 0, len(list))
	for _, bot := range list {
		handles = append(handles, bot.Handle())
	}

	name := strings.TrimSpace(req.GetString("bot", ""))
	if name == "" {
		return telegram.Bot{}, nil, fmt.Errorf("bot is required: one of %s", strings.Join(handles, ", "))
	}

	info, client, ok := r.opts.Bots.Bot(name)
	if !ok {
		return telegram.Bot{}, nil, fmt.Errorf("there is no bot called %q: use one of %s", name, strings.Join(handles, ", "))
	}

	return info, client, nil
}

const accountHelp = "The account to act as: its @username, or its numeric user id, as " +
	"telegram_access_lists lists them. Required: nothing is guessed, even when there is only one account."

const botHelp = "The bot to act as, by @username, as telegram_access_lists lists them. Required."

// chatIDArg reads a chat identifier.
//
// It comes as a string because these identifiers are long negative numbers copied out of
// a Telegram client, and a string survives that trip unchanged.
func chatIDArg(req mcp.CallToolRequest) (int64, error) {
	raw, err := req.RequireString("chat_id")
	if err != nil {
		return 0, err
	}

	raw = strings.TrimSpace(raw)
	chatID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("chat_id %q is not a number: chat identifiers are numbers, "+
			"and names are not accepted", raw)
	}

	if chatID == 0 {
		return 0, errors.New("chat_id 0 is not a chat")
	}

	return chatID, nil
}

// sinceArg reads an optional lower bound on message dates.
func sinceArg(req mcp.CallToolRequest) (time.Time, error) {
	raw := strings.TrimSpace(req.GetString("since", ""))
	if raw == "" {
		return time.Time{}, nil
	}

	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if at, err := time.Parse(layout, raw); err == nil {
			return at.UTC(), nil
		}
	}

	return time.Time{}, fmt.Errorf("since %q is not a date: use 2006-01-02 or a full RFC 3339 timestamp", raw)
}

// fileArg reads one outgoing file.
//
// Either a path on this machine or the content itself. A script has the content and no
// reason to hand its documents to a container; an operator has a path.
func fileArg(req mcp.CallToolRequest) (telegram.OutgoingFile, error) {
	file := telegram.OutgoingFile{
		Name: strings.TrimSpace(req.GetString("file_name", "")),
		Path: strings.TrimSpace(req.GetString("path", "")),
	}

	if encoded := strings.TrimSpace(req.GetString("content_base64", "")); encoded != "" {
		content, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return telegram.OutgoingFile{}, fmt.Errorf("content_base64 is not base64: %w", err)
		}
		file.Content = content
	}

	if _, _, err := file.Bytes(); err != nil {
		return telegram.OutgoingFile{}, err
	}

	return file, nil
}

// filesArg reads a list of outgoing files for an album.
func filesArg(req mcp.CallToolRequest) ([]telegram.OutgoingFile, error) {
	raw, ok := req.GetArguments()["files"]
	if !ok {
		return nil, errors.New("files is required: a list of {path} or {file_name, content_base64}")
	}

	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("files must be a list, got %T", raw)
	}

	files := make([]telegram.OutgoingFile, 0, len(list))
	for index, item := range list {
		fields, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("files[%d] must be an object, got %T", index, item)
		}

		file := telegram.OutgoingFile{
			Name: strings.TrimSpace(stringField(fields, "file_name")),
			Path: strings.TrimSpace(stringField(fields, "path")),
		}

		if encoded := strings.TrimSpace(stringField(fields, "content_base64")); encoded != "" {
			content, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return nil, fmt.Errorf("files[%d].content_base64 is not base64: %w", index, err)
			}
			file.Content = content
		}

		if _, _, err := file.Bytes(); err != nil {
			return nil, fmt.Errorf("files[%d]: %w", index, err)
		}

		files = append(files, file)
	}

	return files, nil
}

func stringField(fields map[string]any, name string) string {
	value, ok := fields[name].(string)
	if !ok {
		return ""
	}
	return value
}

// downloadDir answers where a download may write, or why it may not.
func (r *registry) downloadDir() (string, error) {
	if r.opts.DownloadDir == "" {
		return "", errors.New("this server was started without --download-dir, " +
			"so it has nowhere to save files")
	}

	return r.opts.DownloadDir, nil
}

// toolError turns a failure into an answer that says what went wrong. A failure with no
// words of its own still says that much: an empty error reads to a caller as no answer.
func toolError(err error) *mcp.CallToolResult {
	text := ""
	if err != nil {
		text = strings.TrimSpace(err.Error())
	}
	if text == "" {
		text = "the call failed and Telegram gave no reason"
	}
	return mcp.NewToolResultError(text)
}

// accountSet and botSet adapt the server's own sets to what the tools need.
type accountSet struct{ accounts *telegram.Accounts }

func (s accountSet) Names() []string { return s.accounts.Names() }

func (s accountSet) Account(ref string) (string, Account, bool) {
	key, client, ok := s.accounts.Find(ref)
	if !ok {
		return "", nil, false
	}
	return key, client, true
}

// Accounts wraps the server's accounts for the tools.
func Accounts(accounts *telegram.Accounts) AccountSet { return accountSet{accounts} }

type botSet struct{ bots *telegram.Bots }

func (s botSet) List() []telegram.Bot { return s.bots.List() }

func (s botSet) Bot(username string) (telegram.Bot, Bot, bool) {
	info, client, ok := s.bots.ByUsername(username)
	if !ok {
		return telegram.Bot{}, nil, false
	}
	return info, client, true
}

// Bots wraps the server's bots for the tools.
func Bots(bots *telegram.Bots) BotSet { return botSet{bots} }
