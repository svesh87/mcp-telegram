package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BotAPI is the public Bot API endpoint. It is a field rather than a constant use so
// tests can answer instead of Telegram.
const BotAPI = "https://api.telegram.org"

// botTimeout bounds a single Bot API call. Uploads of large files are the slowest thing
// here, and a call that hangs longer than this is a call nobody is waiting for any more.
const botTimeout = 5 * time.Minute

// BotOptions configures one bot.
type BotOptions struct {
	Token   string
	BaseURL string
	HTTP    *http.Client
}

// BotClient reaches Telegram as one bot over the Bot API.
//
// A bot is a different actor from an account, not a lesser one: it sees only the chats
// it was added to, but inside them it can write. That is why it carries its own rules.
type BotClient struct {
	token string
	base  string
	http  *http.Client
}

// NewBot builds the client. Nothing is called until a tool asks for something.
func NewBot(opts BotOptions) (*BotClient, error) {
	if opts.Token == "" {
		return nil, errors.New("a bot token is required")
	}

	base := opts.BaseURL
	if base == "" {
		base = BotAPI
	}

	httpClient := opts.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: botTimeout}
	}

	return &BotClient{token: opts.Token, base: base, http: httpClient}, nil
}

// Me names the bot itself, which is the cheapest proof that the token works.
func (b *BotClient) Me(ctx context.Context) (Chat, error) {
	var result botUser
	if err := b.call(ctx, "getMe", nil, &result); err != nil {
		return Chat{}, err
	}

	return Chat{
		ID:       result.ID,
		Kind:     ChatKindUser,
		Title:    result.name(),
		Username: result.Username,
	}, nil
}

// ChatInfo names a chat the bot is in.
func (b *BotClient) ChatInfo(ctx context.Context, chatID int64) (Chat, error) {
	var result botChat
	if err := b.call(ctx, "getChat", map[string]any{"chat_id": chatID}, &result); err != nil {
		return Chat{}, err
	}

	return result.chat(), nil
}

// ResolveChat finds the chat a reference leads to, as the bot sees it. The Bot API takes
// a public chat's @username as well as an identifier; an invite link it cannot open at all.
func (b *BotClient) ResolveChat(ctx context.Context, ref ChatRef) (Chat, error) {
	var chatID any
	switch ref.Kind {
	case RefID:
		chatID = ref.ID
	case RefUsername:
		chatID = "@" + ref.Username
	default:
		return Chat{}, errors.New("a bot cannot open an invite link: pick the chat from an account's dialogs, " +
			"or give its identifier")
	}

	var result botChat
	if err := b.call(ctx, "getChat", map[string]any{"chat_id": chatID}, &result); err != nil {
		return Chat{}, fmt.Errorf("the bot cannot see this chat: %w", err)
	}

	return result.chat(), nil
}

// Webhook answers where the bot's updates are delivered, if anywhere. A bot with a webhook
// belongs to some other program: getUpdates does not work for it, and taking the webhook
// down to make it work would break that program, so this server leaves such a bot alone.
func (b *BotClient) Webhook(ctx context.Context) (string, error) {
	var result struct {
		URL string `json:"url"`
	}
	if err := b.call(ctx, "getWebhookInfo", nil, &result); err != nil {
		return "", err
	}
	return result.URL, nil
}

// Updates reads messages sent to the bot.
//
// This is the whole of what a bot may read: the Bot API has no history, so a bot sees a
// message only while it sits in the update queue. Reading with an offset acknowledges
// everything before it, and Telegram then drops those updates for good, which is why
// the offset is the caller's to pass and not this server's to guess.
func (b *BotClient) Updates(ctx context.Context, offset, limit int) ([]Message, error) {
	payload := map[string]any{}
	if offset != 0 {
		payload["offset"] = offset
	}
	if limit > 0 {
		payload["limit"] = limit
	}

	var result []botUpdate
	if err := b.call(ctx, "getUpdates", payload, &result); err != nil {
		return nil, err
	}

	messages := make([]Message, 0, len(result))
	for _, update := range result {
		message := update.message()
		if message == nil {
			continue
		}

		converted := message.convert()
		converted.UpdateID = update.UpdateID
		messages = append(messages, converted)
	}

	return messages, nil
}

// SendMessage sends text as the bot, plain or formatted as opts say.
func (b *BotClient) SendMessage(ctx context.Context, chatID int64, text string, replyTo int, opts TextOptions) (Sent, error) {
	if err := CheckText(text, opts); err != nil {
		return Sent{}, err
	}

	payload := map[string]any{"chat_id": chatID, "text": text}
	if replyTo > 0 {
		payload["reply_to_message_id"] = replyTo
	}
	opts.payload(payload)

	var result botMessage
	if err := b.call(ctx, "sendMessage", payload, &result); err != nil {
		return Sent{}, err
	}

	return Sent{ChatID: chatID, MessageID: result.MessageID}, nil
}

// Edited is what an edit did.
type Edited struct {
	ChatID    int64 `json:"chat_id"`
	MessageID int   `json:"message_id"`
	// Unchanged says the message already read so: Telegram refuses such an edit, and
	// for whoever asked it the message is as wanted.
	Unchanged bool `json:"unchanged,omitempty"`
}

// EditMessage replaces the text of a message the bot sent.
func (b *BotClient) EditMessage(ctx context.Context, chatID int64, messageID int, text string, opts TextOptions) (Edited, error) {
	if messageID <= 0 {
		return Edited{}, errors.New("message_id is required")
	}
	if err := CheckText(text, opts); err != nil {
		return Edited{}, err
	}

	payload := map[string]any{"chat_id": chatID, "message_id": messageID, "text": text}
	opts.payload(payload)

	edited := Edited{ChatID: chatID, MessageID: messageID}
	err := b.call(ctx, "editMessageText", payload, nil)
	var refusal *BotError
	if errors.As(err, &refusal) && strings.Contains(strings.ToLower(refusal.Description), "message is not modified") {
		edited.Unchanged = true
		return edited, nil
	}
	return edited, err
}

// PinMessage pins a message in a chat; silent pins without notifying the members.
func (b *BotClient) PinMessage(ctx context.Context, chatID int64, messageID int, silent bool) error {
	if messageID <= 0 {
		return errors.New("message_id is required")
	}
	return b.call(ctx, "pinChatMessage", map[string]any{
		"chat_id": chatID, "message_id": messageID, "disable_notification": silent,
	}, nil)
}

// UnpinMessage unpins a message, or the latest pinned one when messageID is zero.
func (b *BotClient) UnpinMessage(ctx context.Context, chatID int64, messageID int) error {
	payload := map[string]any{"chat_id": chatID}
	if messageID > 0 {
		payload["message_id"] = messageID
	}
	return b.call(ctx, "unpinChatMessage", payload, nil)
}

// SendFile sends one file as the bot.
func (b *BotClient) SendFile(ctx context.Context, chatID int64, file OutgoingFile, caption string) (Sent, error) {
	content, name, err := file.Bytes()
	if err != nil {
		return Sent{}, err
	}

	fields := map[string]string{"chat_id": strconv.FormatInt(chatID, 10)}
	if caption != "" {
		fields["caption"] = caption
	}

	body, contentType, err := form(fields, map[string]outgoing{"document": {name, content}})
	if err != nil {
		return Sent{}, err
	}

	var result botMessage
	if err := b.post(ctx, "sendDocument", contentType, body, &result); err != nil {
		return Sent{}, err
	}

	return Sent{ChatID: chatID, MessageID: result.MessageID}, nil
}

// SendAlbum sends several files as one message.
//
// One message rather than several because that is what can be forwarded on in one piece:
// the monthly bundle of statements and invoices is read by a person who then passes it
// along, and a dozen separate messages would arrive as a dozen separate forwards.
func (b *BotClient) SendAlbum(ctx context.Context, chatID int64, caption string, files []OutgoingFile) (Sent, error) {
	if len(files) == 0 {
		return Sent{}, errors.New("an album needs at least one file")
	}
	if len(files) > AlbumLimit {
		return Sent{}, fmt.Errorf("Telegram takes at most %d files in one album, got %d: "+
			"send them as several albums", AlbumLimit, len(files))
	}

	attachments := map[string]outgoing{}
	media := make([]map[string]any, 0, len(files))

	for index, file := range files {
		content, name, err := file.Bytes()
		if err != nil {
			return Sent{}, err
		}

		key := fmt.Sprintf("file%d", index)
		attachments[key] = outgoing{name, content}

		item := map[string]any{"type": "document", "media": "attach://" + key}
		// An album carries one caption, and Telegram takes it from the first item.
		if index == 0 && caption != "" {
			item["caption"] = caption
		}
		media = append(media, item)
	}

	description, err := json.Marshal(media)
	if err != nil {
		return Sent{}, fmt.Errorf("building the album: %w", err)
	}

	body, contentType, err := form(map[string]string{
		"chat_id": strconv.FormatInt(chatID, 10),
		"media":   string(description),
	}, attachments)
	if err != nil {
		return Sent{}, err
	}

	var result []botMessage
	if err := b.post(ctx, "sendMediaGroup", contentType, body, &result); err != nil {
		return Sent{}, err
	}

	sent := Sent{ChatID: chatID}
	if len(result) > 0 {
		sent.MessageID = result[0].MessageID
	}

	return sent, nil
}

// outgoing is one file inside a multipart request.
type outgoing struct {
	name    string
	content []byte
}

// form builds the multipart body Telegram takes files in.
func form(fields map[string]string, files map[string]outgoing) (io.Reader, string, error) {
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			return nil, "", fmt.Errorf("building the request: %w", err)
		}
	}

	for field, file := range files {
		part, err := writer.CreateFormFile(field, file.name)
		if err != nil {
			return nil, "", fmt.Errorf("building the request: %w", err)
		}
		if _, err := part.Write(file.content); err != nil {
			return nil, "", fmt.Errorf("building the request: %w", err)
		}
	}

	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("building the request: %w", err)
	}

	return body, writer.FormDataContentType(), nil
}

// Download saves a file the bot can see. Files are addressed by the identifier that
// came with the message, because the Bot API has no other way back to them.
func (b *BotClient) Download(ctx context.Context, fileID, dir string) (SavedFile, error) {
	var file botFile
	if err := b.call(ctx, "getFile", map[string]any{"file_id": fileID}, &file); err != nil {
		return SavedFile{}, err
	}
	if file.FilePath == "" {
		return SavedFile{}, errors.New("Telegram gave no path for this file")
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, b.fileURL(file.FilePath), nil)
	if err != nil {
		return SavedFile{}, fmt.Errorf("building the download request: %w", err)
	}

	response, err := b.http.Do(request)
	if err != nil {
		// The URL carries the token, so only the failure is reported, never the request.
		return SavedFile{}, errors.New("downloading the file failed")
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return SavedFile{}, fmt.Errorf("downloading the file failed with status %d", response.StatusCode)
	}

	path := filepath.Join(dir, SafeName(filepath.Base(file.FilePath)))
	out, err := os.Create(path)
	if err != nil {
		return SavedFile{}, fmt.Errorf("creating %s: %w", path, err)
	}
	defer out.Close()

	written, err := io.Copy(out, response.Body)
	if err != nil {
		return SavedFile{}, fmt.Errorf("writing %s: %w", path, err)
	}

	return SavedFile{Path: path, Size: written}, nil
}

// call sends a JSON request and unpacks the result.
func (b *BotClient) call(ctx context.Context, method string, payload any, out any) error {
	body := &bytes.Buffer{}
	if payload != nil {
		if err := json.NewEncoder(body).Encode(payload); err != nil {
			return fmt.Errorf("building the %s request: %w", method, err)
		}
	}

	return b.post(ctx, method, "application/json", body, out)
}

// post is where every Bot API call ends up.
//
// The bot token sits in the request path, so no error here may quote a URL: an error
// with a URL in it ends up in an agent's transcript, and the token with it.
func (b *BotClient) post(ctx context.Context, method, contentType string, body io.Reader, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.methodURL(method), body)
	if err != nil {
		return fmt.Errorf("building the %s request: %w", method, err)
	}
	request.Header.Set("Content-Type", contentType)

	response, err := b.http.Do(request)
	if err != nil {
		return fmt.Errorf("calling %s failed: the Bot API did not answer", method)
	}
	defer response.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBotResponse))
	if err != nil {
		return fmt.Errorf("reading the %s answer: %w", method, err)
	}

	var envelope struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
		ErrorCode   int             `json:"error_code"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("the %s answer is not the JSON the Bot API documents (status %d)",
			method, response.StatusCode)
	}

	if !envelope.OK {
		code := envelope.ErrorCode
		if code == 0 {
			code = response.StatusCode
		}
		return &BotError{Method: method, Code: code, Description: envelope.Description,
			RetryAfter: time.Duration(envelope.Parameters.RetryAfter) * time.Second}
	}

	if out == nil {
		return nil
	}

	if err := json.Unmarshal(envelope.Result, out); err != nil {
		return fmt.Errorf("the %s result is not the shape this server expects: %w", method, err)
	}

	return nil
}

// BotError is a refusal from the Bot API itself, as opposed to a request that never got
// an answer. RetryAfter is set when Telegram asks to slow down (error 429).
type BotError struct {
	Method      string
	Code        int
	Description string
	RetryAfter  time.Duration
}

func (e *BotError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("%s: %s (error %d)", e.Method, e.Description, e.Code)
	}
	return fmt.Sprintf("%s failed with status %d", e.Method, e.Code)
}

// maxBotResponse caps how much of an answer is read. Bot API answers are small; a
// gigabyte of them is a broken endpoint, not an answer.
const maxBotResponse = 32 << 20

func (b *BotClient) methodURL(method string) string {
	return b.base + "/bot" + url.PathEscape(b.token) + "/" + method
}

func (b *BotClient) fileURL(path string) string {
	return b.base + "/file/bot" + url.PathEscape(b.token) + "/" + path
}
