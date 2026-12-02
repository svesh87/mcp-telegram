package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// registerBot adds the tools that act as a bot.
//
// A bot reads differently from an account: the Bot API keeps no history, so the only
// messages it can read are the ones waiting in its update queue. There is no bot history
// tool for that reason, and its absence is not an omission.
func (r *registry) registerBot(srv *server.MCPServer) {
	srv.AddTool(mcp.NewTool("telegram_bot_info",
		mcp.WithDescription("Name the bot, which is also the cheapest check that its token still works."),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.botInfo)

	srv.AddTool(mcp.NewTool("telegram_bot_chat_info",
		mcp.WithDescription("Name one chat as the bot sees it. The bot has to be a member of it."),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.botChatInfo)

	srv.AddTool(mcp.NewTool("telegram_bot_updates",
		mcp.WithDescription("Read the messages waiting for the bot. "+
			"Messages from chats the bot may not read are dropped and only counted. "+
			"Passing an offset acknowledges every update before it, and Telegram then forgets them, "+
			"so pass one only when the previous batch has been dealt with. A bot with a webhook "+
			"belongs to another program and is refused. A rich message (headings, lists, tables) comes "+
			"as plain text, its blocks one under another, and a message with nothing readable in it, or "+
			"not read whole, says why in \"not_read_reason\"."),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithNumber("offset", mcp.Description("Acknowledge updates before this identifier and read from it on.")),
		mcp.WithNumber("limit", mcp.Description("Cap the number of updates.")),
	), r.botUpdates)

	if r.opts.DownloadDir != "" {
		srv.AddTool(mcp.NewTool("telegram_bot_download",
			mcp.WithDescription("Save a file the bot can see, addressed by the file identifier that "+
				"came with the message."),
			mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
			mcp.WithString("file_id", mcp.Required(), mcp.Description("File identifier from a message attachment.")),
		), r.botDownload)
	}

	if !r.opts.AllowWrite {
		return
	}

	srv.AddTool(mcp.NewTool("telegram_bot_send_message",
		mcp.WithDescription("Send a message as the bot, and answer its message_id. Only chats the owner allowed "+
			"this bot to write to are accepted; others are refused. "+textLimitHelp),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithString("text", mcp.Required(), mcp.Description("Message text.")),
		mcp.WithNumber("reply_to_message_id", mcp.Description("Answer this message.")),
		mcp.WithString("parse_mode", mcp.Description(parseModeHelp), mcp.Enum(telegram.ParseModeHTML)),
		mcp.WithBoolean("disable_link_preview", mcp.Description(linkPreviewHelp)),
	), r.botSendMessage)

	srv.AddTool(mcp.NewTool("telegram_bot_edit_message",
		mcp.WithDescription("Replace the text of a message the bot sent. Only chats the owner allowed this bot "+
			"to write to are accepted. A text the message already has answers unchanged: true. "+textLimitHelp),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithNumber("message_id", mcp.Required(), mcp.Description("The bot's message to edit.")),
		mcp.WithString("text", mcp.Required(), mcp.Description("The new text.")),
		mcp.WithString("parse_mode", mcp.Description(parseModeHelp), mcp.Enum(telegram.ParseModeHTML)),
		mcp.WithBoolean("disable_link_preview", mcp.Description(linkPreviewHelp)),
	), r.botEditMessage)

	srv.AddTool(mcp.NewTool("telegram_bot_pin_message",
		mcp.WithDescription("Pin a message in a chat as the bot, which needs the right to pin there. Only chats "+
			"the owner allowed this bot to write to are accepted."),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithNumber("message_id", mcp.Required(), mcp.Description("The message to pin.")),
		mcp.WithBoolean("silent", mcp.Description("Pin without notifying the members. Default true.")),
	), r.botPinMessage)

	srv.AddTool(mcp.NewTool("telegram_bot_unpin_message",
		mcp.WithDescription("Unpin a message in a chat as the bot, or the latest pinned one when message_id is "+
			"not given. Only chats the owner allowed this bot to write to are accepted."),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithNumber("message_id", mcp.Description("The message to unpin. Default: the latest pinned one.")),
	), r.botUnpinMessage)

	srv.AddTool(mcp.NewTool("telegram_bot_send_file",
		mcp.WithDescription("Send a file as the bot. "+fileHelp),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithString("path", mcp.Description(pathHelp)),
		mcp.WithString("file_name", mcp.Description("Name to send the file under. Required with content_base64.")),
		mcp.WithString("content_base64", mcp.Description("The file itself, base64 encoded.")),
		mcp.WithString("caption", mcp.Description("Text to send with the file.")),
	), r.botSendFile)

	srv.AddTool(mcp.NewTool("telegram_bot_send_album",
		mcp.WithDescription("Send several files as one message, as the bot. "+
			"One message is what can be forwarded on in one piece, which is the point of an album. "+
			"Telegram takes at most ten files per album."),
		mcp.WithString("bot", mcp.Required(), mcp.Description(botHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(chatIDHelp)),
		mcp.WithArray("files", mcp.Required(), mcp.Description(
			"Files as a list of objects: {\"path\": …} or {\"file_name\": …, \"content_base64\": …}."),
			mcp.Items(map[string]any{"type": "object", "properties": map[string]any{
				"path":           map[string]any{"type": "string", "description": pathHelp},
				"file_name":      map[string]any{"type": "string", "description": "Name to send the file under."},
				"content_base64": map[string]any{"type": "string", "description": "The file itself, base64 encoded."},
			}})),
		mcp.WithString("caption", mcp.Description("Text for the album. Telegram shows it once, on the first file.")),
	), r.botSendAlbum)
}

const parseModeHelp = "\"HTML\" to format the text with Telegram's HTML: <b>, <i>, <u>, <s>, <a href=\"…\">, " +
	"<code>, <pre>, <blockquote>, <tg-spoiler>; a literal <, > or & is written &lt;, &gt;, &amp;. The text is " +
	"checked before it is sent, and refused with what is wrong. Omit for plain text."

const linkPreviewHelp = "Keep Telegram from showing a preview of the first link. Default true with parse_mode, " +
	"false without."

var textLimitHelp = fmt.Sprintf("Telegram takes at most %d characters, counted once the formatting is taken out; "+
	"a longer text is refused with its length.", telegram.MaxTextLength)

// textOptions reads parse_mode and disable_link_preview.
func textOptions(req mcp.CallToolRequest) (telegram.TextOptions, error) {
	opts := telegram.TextOptions{ParseMode: strings.TrimSpace(req.GetString("parse_mode", ""))}
	if strings.EqualFold(opts.ParseMode, telegram.ParseModeHTML) {
		opts.ParseMode = telegram.ParseModeHTML
	} else if opts.ParseMode != "" {
		return opts, fmt.Errorf("parse_mode %q is not supported: use %q or leave it out", opts.ParseMode, telegram.ParseModeHTML)
	}
	opts.DisableLinkPreview = req.GetBool("disable_link_preview", opts.ParseMode != "")
	return opts, nil
}

// botTarget reads the bot and the chat a tool acts on, and checks the rules.
func (r *registry) botTarget(req mcp.CallToolRequest, mode access.Mode) (Bot, int64, error) {
	info, client, err := r.bot(req)
	if err != nil {
		return nil, 0, err
	}

	chatID, err := chatIDArg(req)
	if err != nil {
		return nil, 0, err
	}

	if err := r.opts.Rules.Check(access.BotOwner(info.ID), mode, chatID); err != nil {
		return nil, 0, fmt.Errorf("%w (%s)", err, info.Handle())
	}

	return client, chatID, nil
}

func (r *registry) botInfo(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	_, client, err := r.bot(req)
	if err != nil {
		return toolError(err), nil
	}

	me, err := client.Me(ctx)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(me)
}

func (r *registry) botChatInfo(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, err := r.botTarget(req, access.Read)
	if err != nil {
		return toolError(err), nil
	}

	chat, err := client.ChatInfo(ctx, chatID)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(chat)
}

// botUpdates filters what the queue hands over. Anyone can write to a bot, so the queue
// is the one place where messages from chats nobody allowed arrive by themselves.
func (r *registry) botUpdates(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	info, client, err := r.bot(req)
	if err != nil {
		return toolError(err), nil
	}

	if info.Webhook != "" {
		return toolError(fmt.Errorf("%s delivers its updates to a webhook at %s, so it belongs to another "+
			"program: this server does not read its queue", info.Handle(), info.Webhook)), nil
	}

	messages, err := client.Updates(ctx, req.GetInt("offset", 0), req.GetInt("limit", 0))
	if err != nil {
		return toolError(err), nil
	}

	owner := access.BotOwner(info.ID)
	allowed := make([]telegram.Message, 0, len(messages))
	skipped := 0
	lastUpdateID := 0

	for _, message := range messages {
		if message.UpdateID > lastUpdateID {
			lastUpdateID = message.UpdateID
		}

		if !r.opts.Rules.Allowed(owner, access.Read, message.ChatID) {
			skipped++
			continue
		}

		allowed = append(allowed, message)
	}

	return jsonResult(struct {
		Count int `json:"count"`
		// Skipped counts messages from chats the bot may not read. They are reported as a
		// number rather than dropped in silence, so an empty answer can be told apart
		// from an answer that was filtered.
		Skipped int `json:"skipped_not_allowed"`
		// NextOffset acknowledges everything in this batch, filtered messages included.
		NextOffset int                `json:"next_offset,omitempty"`
		Messages   []telegram.Message `json:"messages"`
	}{
		Count:      len(allowed),
		Skipped:    skipped,
		NextOffset: nextOffset(lastUpdateID),
		Messages:   allowed,
	})
}

func nextOffset(lastUpdateID int) int {
	if lastUpdateID == 0 {
		return 0
	}

	return lastUpdateID + 1
}

func (r *registry) botDownload(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	_, client, err := r.bot(req)
	if err != nil {
		return toolError(err), nil
	}

	fileID, err := req.RequireString("file_id")
	if err != nil {
		return toolError(err), nil
	}

	dir, err := r.downloadDir()
	if err != nil {
		return toolError(err), nil
	}

	saved, err := client.Download(ctx, fileID, dir)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(saved)
}

func (r *registry) botSendMessage(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, err := r.botTarget(req, access.Write)
	if err != nil {
		return toolError(err), nil
	}

	text, err := req.RequireString("text")
	if err != nil {
		return toolError(err), nil
	}

	opts, err := textOptions(req)
	if err != nil {
		return toolError(err), nil
	}

	sent, err := client.SendMessage(ctx, chatID, text, req.GetInt("reply_to_message_id", 0), opts)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(sent)
}

func (r *registry) botEditMessage(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, err := r.botTarget(req, access.Write)
	if err != nil {
		return toolError(err), nil
	}
	messageID, err := req.RequireInt("message_id")
	if err != nil {
		return toolError(err), nil
	}
	text, err := req.RequireString("text")
	if err != nil {
		return toolError(err), nil
	}
	opts, err := textOptions(req)
	if err != nil {
		return toolError(err), nil
	}

	edited, err := client.EditMessage(ctx, chatID, messageID, text, opts)
	if err != nil {
		return toolError(err), nil
	}
	return jsonResult(edited)
}

// pinned is what a pin or an unpin answers.
type pinned struct {
	ChatID    int64 `json:"chat_id"`
	MessageID int   `json:"message_id,omitempty"`
	Pinned    bool  `json:"pinned"`
}

func (r *registry) botPinMessage(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, err := r.botTarget(req, access.Write)
	if err != nil {
		return toolError(err), nil
	}
	messageID, err := req.RequireInt("message_id")
	if err != nil {
		return toolError(err), nil
	}

	if err := client.PinMessage(ctx, chatID, messageID, req.GetBool("silent", true)); err != nil {
		return toolError(err), nil
	}
	return jsonResult(pinned{ChatID: chatID, MessageID: messageID, Pinned: true})
}

func (r *registry) botUnpinMessage(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, err := r.botTarget(req, access.Write)
	if err != nil {
		return toolError(err), nil
	}
	messageID := req.GetInt("message_id", 0)

	if err := client.UnpinMessage(ctx, chatID, messageID); err != nil {
		return toolError(err), nil
	}
	return jsonResult(pinned{ChatID: chatID, MessageID: messageID})
}

func (r *registry) botSendFile(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, err := r.botTarget(req, access.Write)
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

func (r *registry) botSendAlbum(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, err := r.botTarget(req, access.Write)
	if err != nil {
		return toolError(err), nil
	}

	files, err := filesArg(req)
	if err != nil {
		return toolError(err), nil
	}

	sent, err := client.SendAlbum(ctx, chatID, req.GetString("caption", ""), files)
	if err != nil {
		return toolError(err), nil
	}

	return jsonResult(sent)
}
