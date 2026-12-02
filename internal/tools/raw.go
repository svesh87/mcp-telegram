package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// The raw tool shows one message the way Telegram sent it, for the day a read comes back
// with something this server did not understand: a not_read_reason, an empty message, a
// field that looks wrong. It reads and nothing else, under the same rules as the history.

func (r *registry) registerRaw(srv *server.MCPServer) {
	srv.AddTool(mcp.NewTool("telegram_user_raw",
		mcp.WithDescription("Show one message as Telegram sent it, for diagnosis: the structure the MTProto "+
			"library decoded, as JSON, with nothing interpreted. Use it when telegram_user_history or "+
			"telegram_user_search answered a message with a \"not_read_reason\", with no text where a client shows "+
			"some, or with anything else that looks wrong; for ordinary reading use those tools. Every "+
			"constructor is named under \"@type\" (message, messageMediaPhoto, pageBlockParagraph) and the "+
			"fields carry the library's names; fields left empty are omitted, and binary fields (photo "+
			"previews, file references) come as their length, {\"bytes\": 29}. Only chats the account may "+
			"read are accepted. An answer too big for max_bytes carries the start of the JSON as a string in "+
			"message_start, with \"truncated\": true."),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp+" A link to the message "+
			"also names the message.")),
		mcp.WithNumber("message_id", mcp.Description("The message to show. Required unless chat_id is a link "+
			"to the message.")),
		mcp.WithNumber("max_bytes", mcp.Description("How big the whole answer may get, in bytes, 1024 to 40960. "+
			"Default 40960.")),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.userRaw)
}

// rawAnswer is one message as Telegram sent it.
type rawAnswer struct {
	ChatID    int64 `json:"chat_id"`
	MessageID int   `json:"message_id"`
	// Bytes is the size of the whole message as JSON, whether or not all of it is here.
	Bytes     int  `json:"bytes"`
	Truncated bool `json:"truncated,omitempty"`
	// Message is the message; MessageStart the start of its JSON, when the whole does not
	// fit: a cut JSON is not JSON any more, so it travels as a string.
	Message      json.RawMessage `json:"message,omitempty"`
	MessageStart string          `json:"message_start,omitempty"`
}

func (r *registry) userRaw(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	client, chatID, messageID, err := r.messageTarget(ctx, req, "the message to show")
	if err != nil {
		return toolError(err), nil
	}
	limit, err := maxBytesArg(req, maxBatchBytes)
	if err != nil {
		return toolError(err), nil
	}

	message, err := client.Raw(ctx, chatID, messageID)
	if err != nil {
		return toolError(err), nil
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return toolError(err), nil
	}

	out := rawAnswer{ChatID: chatID, MessageID: messageID, Bytes: len(encoded)}
	if space := room(limit, out); len(encoded) <= space {
		out.Message = encoded
	} else {
		out.Truncated, out.MessageStart = true, startOf(string(encoded), space)
	}
	return jsonResult(out)
}

// startOf cuts text so that, written as a JSON string, it takes at most limit bytes. The
// quotes inside a JSON grow when it is quoted again, so the cut is tried and shortened
// until it fits.
func startOf(text string, limit int) string {
	for size := min(len(text), limit); size > 0; size = size * 3 / 4 {
		piece := strings.ToValidUTF8(text[:size], "")
		if quoted, err := json.Marshal(piece); err == nil && len(quoted) <= limit {
			return piece
		}
	}
	return ""
}
