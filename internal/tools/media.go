package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// The media tool hands an attachment over as content the caller reads directly: a picture
// as an image, a text as text, a PDF as an embedded PDF. Nothing is written to disk.

func (r *registry) registerMedia(srv *server.MCPServer) {
	srv.AddTool(mcp.NewTool("telegram_user_media",
		mcp.WithDescription("Show the attachment of one message as content: a photo or an image file as an image "+
			"(made smaller when it is large, at most 1600 px on the long side), a text, JSON or CSV file as text "+
			"(the first 200 KB), a PDF as its text (pulled out on the server, the first 200 KB, up to 25 MB files) "+
			"followed by the PDF itself embedded when it is at most 10 MB. Video, audio, archives and the like "+
			"are refused with what is known about them. Nothing is saved on the server."),
		mcp.WithString("account", mcp.Required(), mcp.Description(accountHelp)),
		mcp.WithString("chat_id", mcp.Required(), mcp.Description(userChatHelp+" A link to the message "+
			"also names the message.")),
		mcp.WithNumber("message_id", mcp.Description("The message carrying the attachment. Required unless chat_id "+
			"is a link to the message.")),
		mcp.WithNumber("thread_id", mcp.Description("The thread the message is in; accepted for symmetry with "+
			"the other tools, not needed to find the message.")),
		mcp.WithReadOnlyHintAnnotation(true),
	), r.userMedia)
}

// mediaTimeout bounds one attachment: a download that takes longer is a download the
// caller is better told about than kept waiting for.
const mediaTimeout = 3 * time.Minute

// userMedia answers with the attachment, or with an error that says what went wrong: never
// with nothing. A panic deep in decoding a picture or a PDF becomes an error like any other.
func (r *registry) userMedia(ctx context.Context, req mcp.CallToolRequest) (result *mcp.CallToolResult, _ error) {
	defer func() {
		if failure := recover(); failure != nil {
			result = toolError(fmt.Errorf("reading the attachment failed unexpectedly: %v", failure))
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, mediaTimeout)
	defer cancel()

	result = r.media(ctx, req)
	if result.IsError && ctx.Err() != nil {
		result = toolError(fmt.Errorf("reading the attachment took longer than %s: try again, or a smaller file", mediaTimeout))
	}
	return result, nil
}

// messageTarget reads the account, the chat and the one message a reading tool acts on, and
// checks the rules: a chat the account may not read is refused before Telegram is asked
// anything. The message is named by message_id or by a link to it in chat_id; what says
// which message the tool wants, for the refusal.
func (r *registry) messageTarget(ctx context.Context, req mcp.CallToolRequest, what string) (Account, int64, int, error) {
	name, client, err := r.account(req)
	if err != nil {
		return nil, 0, 0, err
	}
	chatID, ref, err := chatOrLink(ctx, req, client)
	if err != nil {
		return nil, 0, 0, err
	}
	if err := r.opts.Rules.Check(access.AccountOwner(name), access.Read, chatID); err != nil {
		return nil, 0, 0, err
	}

	messageID := req.GetInt("message_id", 0)
	if messageID == 0 {
		messageID = ref.Message
	}
	if messageID <= 0 {
		return nil, 0, 0, fmt.Errorf("message_id is required: %s, or a link to it in chat_id", what)
	}

	return client, chatID, messageID, nil
}

func (r *registry) media(ctx context.Context, req mcp.CallToolRequest) *mcp.CallToolResult {
	client, chatID, messageID, err := r.messageTarget(ctx, req, "the message carrying the attachment")
	if err != nil {
		return toolError(err)
	}

	content, err := client.Media(ctx, chatID, messageID)
	if err != nil {
		return toolError(err)
	}

	about, err := json.Marshal(struct {
		ChatID    int64 `json:"chat_id"`
		MessageID int   `json:"message_id"`
		telegram.MediaContent
		Bytes int `json:"bytes"`
	}{ChatID: chatID, MessageID: messageID, MediaContent: content, Bytes: len(content.Data)})
	if err != nil {
		return toolError(err)
	}

	result := &mcp.CallToolResult{Content: []mcp.Content{mcp.NewTextContent(string(about))}}
	encode := func() string { return base64.StdEncoding.EncodeToString(content.Data) }

	switch content.Kind {
	case telegram.MediaImage:
		result.Content = append(result.Content, mcp.NewImageContent(encode(), content.MimeType))

	case telegram.MediaText:
		text := string(content.Data)
		if !utf8.ValidString(text) {
			text = string([]rune(text))
		}
		if content.Truncated {
			text += fmt.Sprintf("\n\n[truncated: only the first %d KB of the file are shown]", len(content.Data)>>10)
		}
		result.Content = append(result.Content, mcp.NewTextContent(text))

	case telegram.MediaPDF:
		// The text first: not every client can read a PDF, and every client can read text.
		text := "The attachment is a PDF: " + content.TextNote + "."
		if content.Text != "" {
			text += "\n\n" + content.Text
		}
		result.Content = append(result.Content, mcp.NewTextContent(text))

		if len(content.Data) <= telegram.MediaEmbedBytes {
			result.Content = append(result.Content, mcp.NewEmbeddedResource(mcp.BlobResourceContents{
				URI:      fmt.Sprintf("telegram://chat/%d/message/%d/attachment.pdf", chatID, messageID),
				MIMEType: content.MimeType,
				Blob:     encode(),
			}))
		} else {
			result.Content = append(result.Content, mcp.NewTextContent(fmt.Sprintf(
				"The PDF itself is %.1f MB, more than the %d MB embedded in an answer; its text is above.",
				float64(len(content.Data))/(1<<20), telegram.MediaEmbedBytes>>20)))
		}
	}

	return result
}
