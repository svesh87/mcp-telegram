package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// registerUser adds the tools that act as an account. Writing tools are added only when
// the server was started with writing enabled, so a read-only server does not even
// advertise them.
func (r *registry) registerUser(srv *server.MCPServer) {
	srv.AddTool(mcp.NewTool("telegram_user_chats",
		mcp.WithDescription("List the chats this server may read as an account, with their titles. "+
			"Without an account, every account's chats come back grouped by account. Chats the account "+
			"cannot see are reported separately, which is how a stale rule shows up."),
		mcp.WithString("account", mcp.Description("One account, by @username or user id. Omit to list every account.")),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.userChats)

	srv.AddTool(mcp.NewTool("telegram_user_chat_info",
		mcp.WithDescription("Name one chat as the account sees it: kind, title, username."),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp)),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.userChatInfo)

	srv.AddTool(mcp.NewTool("telegram_user_history",
		mcp.WithDescription("Read a chat as the account, or one thread of it, oldest message first. "+
			"Which messages: with since or min_id AND a limit, the FIRST limit messages after that point "+
			"(a read forward, for catching up), with has_more and next_min_id to ask for the next ones; "+
			"with only a limit, the LATEST limit messages; without a limit, everything (down to since or "+
			"min_id if given), paginating for as long as it takes. Every message carries its identifier, "+
			"date, author, text, the names of its attachments, its thread_id when it is in a forum topic "+
			"or a comment thread, and a link when the chat has links. A rich message (headings, lists, "+
			"tables) comes as plain text, its blocks one under another. A message that could not be read "+
			"whole says what is missing and why in \"not_read_reason\"; telegram_user_raw shows such a message as "+
			"Telegram sent it."),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp)),
		mcp.WithNumber("thread_id", mcp.Description(threadHelp)),
		mcp.WithString("format", mcp.Description(formatHelp+" Default \"full\".")),
		mcp.WithNumber("max_bytes", mcp.Description(maxBytesHelp+" Default 40960 for compact, no cap for full "+
			"unless given; a read of the latest keeps the newest messages, a read forward or a search the first.")),
		mcp.WithNumber("limit", mcp.Description("At most this many messages: the first ones after since or min_id "+
			"when either is given, the latest ones otherwise. Omit to read everything.")),
		mcp.WithString("since", mcp.Description("Only messages from this date on (2006-01-02 or RFC 3339).")),
		mcp.WithNumber("min_id", mcp.Description("Only messages after this identifier: pass next_min_id of a "+
			"previous read to continue it.")),
		mcp.WithNumber("offset_id", mcp.Description("Start below this message identifier, to walk further back. "+
			"An answer with \"incomplete\": true (Telegram asked to wait) gives next_offset_id to go on from.")),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.userHistory)

	srv.AddTool(mcp.NewTool("telegram_user_search",
		mcp.WithDescription("Search text inside one chat as the account, or inside one thread of it. "+
			"Search is per chat on purpose: a global search would reach chats nobody allowed."),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp)),
		mcp.WithString("query", mcp.Required(), mcp.Description("Text to look for.")),
		mcp.WithNumber("thread_id", mcp.Description(threadHelp)),
		mcp.WithString("format", mcp.Description(formatHelp+" Default \"full\".")),
		mcp.WithNumber("max_bytes", mcp.Description(maxBytesHelp+" Default 40960 for compact, no cap for full "+
			"unless given; a read of the latest keeps the newest messages, a read forward or a search the first.")),
		mcp.WithNumber("limit", mcp.Description("Cap the number of matches.")),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.userSearch)

	srv.AddTool(mcp.NewTool("telegram_user_topics",
		mcp.WithDescription("List the topics of a forum (a supergroup split into topics) as the account: "+
			"each topic's id, which is the thread_id the history and search tools take, its title, its "+
			"latest message and when it was written, and unread count. A chat that is not a forum is refused."),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp)),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.userTopics)

	if r.opts.DownloadDir != "" {
		srv.AddTool(mcp.NewTool("telegram_user_download",
			mcp.WithDescription("Save the file attached to a message and answer with its path. "+
				"The file lands in the directory this server was configured with, under a name built "+
				"from the chat and message identifiers."),
			mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
			mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp)),
			mcp.WithNumber("message_id", mcp.Required(), mcp.Description("Message carrying the file.")),
		), r.userDownload)
	}

	if !r.opts.AllowWrite {
		return
	}

	srv.AddTool(mcp.NewTool("telegram_user_send_message",
		mcp.WithDescription("Send a message to a chat as the account. Only chats the owner allowed this "+
			"account to write to are accepted; others are refused."),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithString("text", mcp.Required(), mcp.Description("Message text.")),
		mcp.WithNumber("reply_to_message_id", mcp.Description("Answer this message.")),
	), r.userSendMessage)

	srv.AddTool(mcp.NewTool("telegram_user_send_file",
		mcp.WithDescription("Send a file to a chat as the account. "+fileHelp),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithString("path", mcp.Description(pathHelp)),
		mcp.WithString("file_name", mcp.Description("Name to send the file under. Required with content_base64.")),
		mcp.WithString("content_base64", mcp.Description("The file itself, base64 encoded.")),
		mcp.WithString("caption", mcp.Description("Text to send with the file.")),
	), r.userSendFile)
}

const chatIDHelp = "Chat identifier as a Telegram client shows it: negative for groups and channels, " +
	"positive for people. Names are not accepted."

const userChatHelp = "The chat: its identifier as a Telegram client shows it (negative for groups and " +
	"channels, positive for people), or a t.me link to the chat or to a message in it " +
	"(t.me/name/55, t.me/name/8/55 for message 55 in topic 8, t.me/c/1234567890/55). A link to a " +
	"message also names the thread to read: the topic, or the message's comments. Titles are not accepted, " +
	"and access is decided by the chat the link leads to."

const threadHelp = "Read one thread only: a forum topic by its id (telegram_user_topics lists them), or " +
	"the comments or replies under a message by the message's id. Overrides a thread named by a link."

const fileHelp = "Give the file either as a path on the machine running this server or as " +
	"content_base64 with a file_name, not both."

const pathHelp = "Path to the file on the machine running this server."

// accountChats is one account's part of a chat list.
type accountChats struct {
	Account    string      `json:"account"`
	ID         string      `json:"id"`
	Chats      []chatEntry `json:"chats"`
	NotVisible []int64     `json:"not_visible,omitempty"`
	Error      string      `json:"error,omitempty"`
}

type chatEntry struct {
	telegram.Chat
	Write bool `json:"write"`
}

func (r *registry) userChats(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	names := r.opts.Accounts.Names()

	if req.GetString("account", "") != "" {
		name, _, err := r.account(req)
		if err != nil {
			return toolError(err), nil
		}
		names = []string{name}
	}

	payload := struct {
		Accounts []accountChats `json:"accounts"`
	}{Accounts: []accountChats{}}

	for _, name := range names {
		_, client, ok := r.opts.Accounts.Account(name)
		if !ok {
			continue
		}
		payload.Accounts = append(payload.Accounts, r.chatsOf(ctx, name, client))
	}

	return jsonResult(payload)
}

// chatsOf filters one account's dialog list down to its rules. The dialog list is wider
// than the rules, so it is filtered here rather than handed over: a caller must not learn
// about chats it may not read. One account that is down does not spoil the answer for
// the others; it carries its error instead.
func (r *registry) chatsOf(ctx context.Context, name string, client Account) accountChats {
	result := accountChats{Account: client.Account().Handle(name), ID: name, Chats: []chatEntry{}}
	owner := access.AccountOwner(name)

	allowed := r.opts.Rules.Chats(owner, access.Read)
	if len(allowed) == 0 {
		return result
	}

	visible, err := client.Chats(ctx)
	if err != nil {
		result.Error = err.Error()
		return result
	}

	known := map[int64]telegram.Chat{}
	for _, chat := range visible {
		known[chat.ID] = chat
	}

	for _, chatID := range allowed {
		chat, ok := known[chatID]
		if !ok {
			result.NotVisible = append(result.NotVisible, chatID)
			continue
		}

		result.Chats = append(result.Chats, chatEntry{
			Chat:  chat,
			Write: r.opts.Rules.Allowed(owner, access.Write, chatID),
		})
	}

	return result
}

// target reads the account and the chat a tool acts on, and checks the rules. Every
// account tool that touches a chat starts here, so the check cannot be forgotten.
//
// A reading tool also takes a t.me link for the chat, and the answer then carries the
// thread the link points at. A writing tool takes the identifier only: a message sent by a
// link to a topic would land outside the topic, which is not what anyone sending by that
// link means.
func (r *registry) target(ctx context.Context, req mcp.CallToolRequest, mode access.Mode) (Account, int64, int, error) {
	name, client, err := r.account(req)
	if err != nil {
		return nil, 0, 0, err
	}

	chatID, thread := int64(0), 0
	if mode == access.Write {
		chatID, err = chatIDArg(req)
	} else {
		var ref telegram.ChatRef
		chatID, ref, err = chatOrLink(ctx, req, client)
		thread = ref.Thread
		if thread == 0 {
			thread = ref.Message
		}
	}
	if err != nil {
		return nil, 0, 0, err
	}

	if err := r.opts.Rules.Check(access.AccountOwner(name), mode, chatID); err != nil {
		return nil, 0, 0, err
	}

	return client, chatID, thread, nil
}

// chatOrLink reads chat_id as an identifier or as a link, and answers what the link points
// at inside the chat. For reading, a link to a message names the thread as well: its topic
// when it has one, the message itself otherwise, which is how a forum topic (t.me/name/8)
// and a post's comments (t.me/name/55) are both written.
func chatOrLink(ctx context.Context, req mcp.CallToolRequest, client Account) (int64, telegram.ChatRef, error) {
	raw, err := req.RequireString("chat_id")
	if err != nil {
		return 0, telegram.ChatRef{}, err
	}

	if _, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil {
		chatID, err := chatIDArg(req)
		return chatID, telegram.ChatRef{}, err
	}

	ref, err := telegram.ParseChatRef(raw)
	if err != nil {
		return 0, telegram.ChatRef{}, fmt.Errorf("chat_id %q is neither a chat identifier nor a t.me link: %w", raw, err)
	}

	switch ref.Kind {
	case telegram.RefInvite:
		return 0, telegram.ChatRef{}, errors.New("invite links are not accepted here: give the chat's identifier or a link to a message in it")
	case telegram.RefUsername:
		chat, err := client.ResolveChat(ctx, ref)
		if err != nil {
			return 0, telegram.ChatRef{}, err
		}
		ref.ID = chat.ID
	}

	return ref.ID, ref, nil
}

// threadArg reads thread_id, which wins over a thread named by a link.
func threadArg(req mcp.CallToolRequest, fromLink int) (int, error) {
	thread := req.GetInt("thread_id", 0)
	if thread < 0 {
		return 0, fmt.Errorf("thread_id %d is not a thread", thread)
	}
	if thread == 0 {
		thread = fromLink
	}
	return thread, nil
}

func (r *registry) userTopics(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, _, err := r.target(ctx, req, access.Read)
	if err != nil {
		return toolError(err), nil
	}

	topics, err := client.Topics(ctx, chatID)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(struct {
		ChatID int64            `json:"chat_id"`
		Count  int              `json:"count"`
		Topics []telegram.Topic `json:"topics"`
	}{ChatID: chatID, Count: len(topics), Topics: topics})
}

func (r *registry) userChatInfo(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, _, err := r.target(ctx, req, access.Read)
	if err != nil {
		return toolError(err), nil
	}

	chat, err := client.ChatInfo(ctx, chatID)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(chat)
}

func (r *registry) userHistory(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, linked, err := r.target(ctx, req, access.Read)
	if err != nil {
		return toolError(err), nil
	}

	since, err := sinceArg(req)
	if err != nil {
		return toolError(err), nil
	}

	thread, err := threadArg(req, linked)
	if err != nil {
		return toolError(err), nil
	}

	format, err := formatArg(req, formatFull)
	if err != nil {
		return toolError(err), nil
	}
	maxBytes, err := maxBytesArg(req, defaultCap(format))
	if err != nil {
		return toolError(err), nil
	}

	page, err := client.Read(ctx, chatID, telegram.HistoryOptions{
		Limit:    req.GetInt("limit", 0),
		Since:    since,
		MinID:    req.GetInt("min_id", 0),
		OffsetID: req.GetInt("offset_id", 0),
		ThreadID: thread,
	})

	type answer struct {
		ChatID int64 `json:"chat_id"`
		Count  int   `json:"count"`
		// Order says which end of the chat the messages came from: "first_after" for a read
		// forward from since or min_id, "latest" for a read back from the newest message.
		Order        string `json:"order"`
		HasMore      *bool  `json:"has_more,omitempty"`
		NextMinID    int    `json:"next_min_id,omitempty"`
		Incomplete   bool   `json:"incomplete,omitempty"`
		Reason       string `json:"reason,omitempty"`
		NextOffsetID int    `json:"next_offset_id,omitempty"`
		LinkBase     string `json:"link_base,omitempty"`
		LinkThread   int    `json:"link_thread,omitempty"`
		// Trimmed says the answer was cut to max_bytes: a read forward goes on from
		// next_min_id, a read of the latest goes further back from next_offset_id.
		Trimmed  bool `json:"trimmed,omitempty"`
		Messages any  `json:"messages"`
	}

	var quoted map[int]string
	if format == formatCompact && len(page.Messages) > 0 {
		quoted = quotes(ctx, client, chatID, page.Messages)
	}
	// max_bytes caps the whole answer, so the messages get what the envelope leaves.
	envelope := answer{ChatID: chatID, Order: "first_after", Messages: []any{}}
	if errors.As(err, new(*telegram.Incomplete)) {
		envelope.Incomplete, envelope.Reason = true, err.Error()
	}
	shape, kept := trimmed(page.Messages, format, thread, room(maxBytes, envelope), quoted, !page.Forward)
	out := answer{ChatID: chatID, Count: len(kept), Order: "latest", Messages: shape, Trimmed: len(kept) < len(page.Messages)}
	if format == formatCompact {
		out.LinkBase, out.LinkThread = linkBase(kept)
	}
	if page.Forward {
		out.Order = "first_after"
		hasMore := page.HasMore || out.Trimmed
		out.HasMore = &hasMore
		if len(kept) > 0 {
			out.NextMinID = kept[len(kept)-1].ID
		}
	} else if out.Trimmed && len(kept) > 0 {
		out.NextOffsetID = kept[0].ID
	}

	// A read Telegram cut short answers with what it got and where to go on from.
	var incomplete *telegram.Incomplete
	if errors.As(err, &incomplete) {
		out.Incomplete, out.Reason = true, incomplete.Reason
		out.NextOffsetID, out.NextMinID = incomplete.NextOffsetID, incomplete.NextMinID
		return jsonResult(out)
	}
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(out)
}

func (r *registry) userSearch(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, linked, err := r.target(ctx, req, access.Read)
	if err != nil {
		return toolError(err), nil
	}

	query, err := req.RequireString("query")
	if err != nil {
		return toolError(err), nil
	}

	thread, err := threadArg(req, linked)
	if err != nil {
		return toolError(err), nil
	}

	format, err := formatArg(req, formatFull)
	if err != nil {
		return toolError(err), nil
	}
	maxBytes, err := maxBytesArg(req, defaultCap(format))
	if err != nil {
		return toolError(err), nil
	}

	messages, err := client.Search(ctx, chatID, query, req.GetInt("limit", 0), thread)
	if err != nil {
		return toolError(err), nil
	}

	if format == formatCompact || maxBytes > 0 {
		var quoted map[int]string
		if format == formatCompact {
			quoted = quotes(ctx, client, chatID, messages)
		}
		type answer struct {
			ChatID     int64  `json:"chat_id"`
			Count      int    `json:"count"`
			Trimmed    bool   `json:"trimmed,omitempty"`
			LinkBase   string `json:"link_base,omitempty"`
			LinkThread int    `json:"link_thread,omitempty"`
			Messages   any    `json:"messages"`
		}
		limit := room(maxBytes, answer{ChatID: chatID, Messages: []any{}})
		shape, kept := trimmed(messages, format, thread, limit, quoted, false)
		base, linkThread := linkBase(kept)
		if format != formatCompact {
			base, linkThread = "", 0
		}
		return jsonResult(answer{ChatID: chatID, Count: len(kept), Trimmed: len(kept) < len(messages), LinkBase: base, LinkThread: linkThread, Messages: shape})
	}

	return messagesResult(chatID, messages)
}

func (r *registry) userDownload(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, _, err := r.target(ctx, req, access.Read)
	if err != nil {
		return toolError(err), nil
	}

	messageID, err := req.RequireInt("message_id")
	if err != nil {
		return toolError(err), nil
	}

	dir, err := r.downloadDir()
	if err != nil {
		return toolError(err), nil
	}

	saved, err := client.Download(ctx, chatID, messageID, dir)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(saved)
}

func (r *registry) userSendMessage(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, _, err := r.target(ctx, req, access.Write)
	if err != nil {
		return toolError(err), nil
	}

	text, err := req.RequireString("text")
	if err != nil {
		return toolError(err), nil
	}

	sent, err := client.SendMessage(ctx, chatID, text, req.GetInt("reply_to_message_id", 0))
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(sent)
}

func (r *registry) userSendFile(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, _, err := r.target(ctx, req, access.Write)
	if err != nil {
		return toolError(err), nil
	}

	file, err := fileArg(req)
	if err != nil {
		return toolError(err), nil
	}

	sent, err := client.SendFile(ctx, chatID, file, req.GetString("caption", ""))
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(sent)
}

// messagesResult wraps a history or search answer. The count is there because a caller
// reading a year of one chat needs to know whether it got everything.
func messagesResult(chatID int64, messages []telegram.Message) (*mcp.CallToolResult, error) {
	return jsonResult(struct {
		ChatID   int64              `json:"chat_id"`
		Count    int                `json:"count"`
		Messages []telegram.Message `json:"messages"`
	}{ChatID: chatID, Count: len(messages), Messages: messages})
}
