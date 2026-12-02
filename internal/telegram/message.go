// Package telegram reaches Telegram as user accounts over MTProto and as bots over the Bot
// API. Both answer in the same message shape, so a caller reading one chat does not have
// to know which of them fetched it.
package telegram

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/gotd/td/tg"
)

// Message is one message, with every field a caller has asked for so far: who wrote
// it, when, what it says, what hangs off it, and what it answers. The previous server
// returned text only, which meant every real question needed a second pass over the
// same history.
type Message struct {
	ID               int        `json:"id"`
	ChatID           int64      `json:"chat_id"`
	Date             time.Time  `json:"date"`
	Edited           *time.Time `json:"edited,omitempty"`
	Author           Author     `json:"author"`
	Text             string     `json:"text,omitempty"`
	ReplyToMessageID int        `json:"reply_to_message_id,omitempty"`
	// ThreadID is the thread the message belongs to: its forum topic, or the post whose
	// comments it is part of. It is how a plain history read tells topics apart.
	ThreadID    int          `json:"thread_id,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Outgoing    bool         `json:"outgoing,omitempty"`
	// Service holds the kind of a service message ("someone joined the group"), which
	// carries no text but does carry meaning when reading a history in order.
	Service string `json:"service,omitempty"`
	// UpdateID is set only on messages the bot read from its update queue. The caller
	// needs it to ask for the next batch, since the queue is acknowledged by offset.
	UpdateID int `json:"update_id,omitempty"`
	// Links are the addresses hidden behind words in the text. Telegram keeps them beside
	// the message rather than in it, so a caller reading only the text would never see them.
	Links []Link `json:"links,omitempty"`
	// Link opens the message in a Telegram client, for chats that have links: public ones
	// by username, private supergroups and channels by number. Others have none.
	Link string `json:"link,omitempty"`
	// NotReadReason says what of the message this server could not hand over, and why: a message
	// with nothing readable in it (its constructor and the fields Telegram filled), rich
	// message blocks left out of the text, a rich message that came only in part. Empty
	// when everything was read. A message with no text and no explanation reads as a bug.
	NotReadReason string `json:"not_read_reason,omitempty"`

	// partial marks a rich message Telegram sent only a part of, for the read to fetch the
	// rest.
	partial bool
}

// note adds an explanation to NotReadReason.
func (m *Message) note(text string) {
	if m.NotReadReason != "" {
		m.NotReadReason += "; "
	}
	m.NotReadReason += text
}

// threadOf reads the thread a message belongs to off its reply header. In a forum, a
// message that answers nobody in particular points straight at its topic.
func threadOf(header *tg.MessageReplyHeader) int {
	switch {
	case header.ReplyToTopID != 0:
		return header.ReplyToTopID
	case header.ForumTopic:
		return header.ReplyToMsgID
	default:
		return 0
	}
}

// MessageLink builds the address of a message in a Telegram client, or "" for a chat that
// has none: a person or a basic group. A public chat is reached by its username; a private
// supergroup or channel by its plain number, which only its members can open.
func MessageLink(chat Chat, messageID, threadID int) string {
	var base string
	switch {
	case chat.Username != "" && chat.Kind != ChatKindUser:
		base = "https://t.me/" + chat.Username
	case ChatKindOf(chat.ID) == ChatKindChannel:
		base = fmt.Sprintf("https://t.me/c/%d", -chat.ID-1_000_000_000_000)
	default:
		return ""
	}

	link := fmt.Sprintf("%s/%d", base, messageID)
	if threadID != 0 && threadID != messageID {
		link += fmt.Sprintf("?thread=%d", threadID)
	}
	return link
}

// Link is an address the text does not spell out: the words a reader sees, and where they
// lead. Bare URLs are already in the text and are not repeated here.
type Link struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// Author is the sender. Channel posts and anonymous group admins have no user behind
// them, so Kind says what the identifier means instead of leaving a bare number.
type Author struct {
	ID       int64  `json:"id,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
	Bot      bool   `json:"bot,omitempty"`
}

// Attachment describes a file on a message without downloading it. Names and sizes are
// enough to decide whether the file is worth fetching, and that decision belongs to
// the caller.
type Attachment struct {
	Kind     string `json:"kind"`
	FileName string `json:"file_name,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Size     int64  `json:"size,omitempty"`
	// Width and Height are a picture's or a video's, and Duration a recording's in
	// seconds, when Telegram says.
	Width    int     `json:"width,omitempty"`
	Height   int     `json:"height,omitempty"`
	Duration float64 `json:"duration,omitempty"`
	// FileID identifies the file for a download. On MTProto it is the document or photo
	// identifier; on the Bot API it is the opaque file_id.
	FileID string `json:"file_id,omitempty"`
}

// Attachment kinds. These are the caller's vocabulary, not Telegram's: MTProto and the
// Bot API describe the same photo in different words.
const (
	KindPhoto     = "photo"
	KindDocument  = "document"
	KindVideo     = "video"
	KindAudio     = "audio"
	KindVoice     = "voice"
	KindSticker   = "sticker"
	KindAnimation = "animation"
	KindWebPage   = "web_page"
	KindGeo       = "geo"
	KindContact   = "contact"
	KindPoll      = "poll"
	KindOther     = "other"
)

// Entities resolves the peer identifiers inside a message. MTProto sends senders in a
// separate list beside the messages, so a message on its own cannot name its author.
type Entities struct {
	users    map[int64]*tg.User
	chats    map[int64]*tg.Chat
	channels map[int64]*tg.Channel
}

// NewEntities indexes the users and chats that came with a response.
func NewEntities(users []tg.UserClass, chats []tg.ChatClass) *Entities {
	e := &Entities{
		users:    map[int64]*tg.User{},
		chats:    map[int64]*tg.Chat{},
		channels: map[int64]*tg.Channel{},
	}

	for _, raw := range users {
		if user, ok := raw.(*tg.User); ok {
			e.users[user.ID] = user
		}
	}

	for _, raw := range chats {
		switch chat := raw.(type) {
		case *tg.Chat:
			e.chats[chat.ID] = chat
		case *tg.Channel:
			e.channels[chat.ID] = chat
		}
	}

	return e
}

// entitiesOf adapts gotd's own entity storage, which the pagination helpers hand out
// with every page.
func entitiesOf(source peerEntities) *Entities {
	return &Entities{
		users:    source.Users(),
		chats:    source.Chats(),
		channels: source.Channels(),
	}
}

// peerEntities is the part of gotd's entity storage this package reads. Declared here
// rather than imported as a type so the conversion stays testable without building one
// of theirs.
type peerEntities interface {
	Users() map[int64]*tg.User
	Chats() map[int64]*tg.Chat
	Channels() map[int64]*tg.Channel
}

// usersOf and chatsOf flatten the entity maps back into the lists the cache fills from.
func usersOf(users map[int64]*tg.User) []tg.UserClass {
	list := make([]tg.UserClass, 0, len(users))
	for _, user := range users {
		list = append(list, user)
	}
	return list
}

func chatsOf(chats map[int64]*tg.Chat, channels map[int64]*tg.Channel) []tg.ChatClass {
	list := make([]tg.ChatClass, 0, len(chats)+len(channels))
	for _, chat := range chats {
		list = append(list, chat)
	}
	for _, channel := range channels {
		list = append(list, channel)
	}
	return list
}

// Author names a peer as far as the entity lists allow. An unknown peer still gets its
// identifier and kind, because a message with an unnamed author is more useful than a
// failed read.
func (e *Entities) Author(peer tg.PeerClass) Author {
	switch p := peer.(type) {
	case *tg.PeerUser:
		author := Author{ID: p.UserID, Kind: "user"}
		if user, ok := e.users[p.UserID]; ok {
			author.Name = userName(user)
			author.Username = user.Username
			author.Bot = user.Bot
		}
		return author
	case *tg.PeerChat:
		author := Author{ID: p.ChatID, Kind: "chat"}
		if chat, ok := e.chats[p.ChatID]; ok {
			author.Name = chat.Title
		}
		return author
	case *tg.PeerChannel:
		author := Author{ID: p.ChannelID, Kind: "channel"}
		if channel, ok := e.channels[p.ChannelID]; ok {
			author.Name = channel.Title
			author.Username = channel.Username
		}
		return author
	default:
		return Author{}
	}
}

func userName(user *tg.User) string {
	name := strings.TrimSpace(user.FirstName + " " + user.LastName)
	if name != "" {
		return name
	}

	return user.Username
}

// ConvertMessages maps a history response into the caller's shape. Messages Telegram
// reports as deleted (messageEmpty) are dropped: they carry an identifier and nothing
// else.
func ConvertMessages(raw []tg.MessageClass, chatID int64, entities *Entities) []Message {
	messages := make([]Message, 0, len(raw))

	for _, item := range raw {
		message, ok := ConvertMessage(item, chatID, entities)
		if !ok {
			continue
		}
		messages = append(messages, message)
	}

	return messages
}

// ConvertMessage maps one message. The second result is false for messages with no
// content at all: deleted ones, and kinds this server has no name for.
//
// A rich message keeps its content in blocks instead of the plain string, and the blocks are
// flattened into Text here (rich.go). A message that still has nothing to show says why in
// NotReadReason rather than coming back as an identifier and a date.
func ConvertMessage(raw tg.MessageClass, chatID int64, entities *Entities) (Message, bool) {
	switch m := raw.(type) {
	case *tg.Message:
		message := Message{
			ID:       m.ID,
			ChatID:   chatID,
			Date:     time.Unix(int64(m.Date), 0).UTC(),
			Text:     m.Message,
			Outgoing: m.Out,
		}

		if m.FromID != nil {
			message.Author = entities.Author(m.FromID)
		} else {
			// A channel post and a message in a private chat both leave from_id out: the
			// sender is the chat itself.
			message.Author = entities.Author(m.PeerID)
		}

		if m.EditDate != 0 {
			at := time.Unix(int64(m.EditDate), 0).UTC()
			message.Edited = &at
		}

		if header, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
			message.ReplyToMessageID = header.ReplyToMsgID
			message.ThreadID = threadOf(header)
			// A message straight in a topic answers the topic, not a person.
			if header.ForumTopic && header.ReplyToTopID == 0 {
				message.ReplyToMessageID = 0
			}
		}

		if m.Media != nil {
			if attachment, ok := ConvertMedia(m.Media); ok {
				message.Attachments = append(message.Attachments, attachment)
			}
		}

		message.Links = LinksOf(m.Message, m.Entities)

		if rich, ok := richOf(m); ok {
			message.addRich(rich)
		}
		if message.Text == "" && len(message.Attachments) == 0 {
			message.note(nothingReadable(m))
		}

		return message, true

	case *tg.MessageService:
		message := Message{
			ID:      m.ID,
			ChatID:  chatID,
			Date:    time.Unix(int64(m.Date), 0).UTC(),
			Service: serviceName(m.Action),
		}

		if m.FromID != nil {
			message.Author = entities.Author(m.FromID)
		}

		// A service message can point at another one: "pinned a message" is only useful
		// together with which message was pinned.
		if header, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
			message.ReplyToMessageID = header.ReplyToMsgID
			message.ThreadID = threadOf(header)
		}
		// The message that opens a topic is the topic: its identifier is the topic's.
		if _, ok := m.Action.(*tg.MessageActionTopicCreate); ok {
			message.ThreadID = m.ID
		}

		return message, true

	default:
		return Message{}, false
	}
}

// ConvertMedia describes an attachment. Media Telegram sends as unsupported, or as a
// type this server has no name for, still comes back as "other" rather than vanishing:
// a message that says "here is the invoice" with no visible attachment reads as a bug.
func ConvertMedia(media tg.MessageMediaClass) (Attachment, bool) {
	switch m := media.(type) {
	case *tg.MessageMediaPhoto:
		return photoAttachment(m.Photo), true

	case *tg.MessageMediaDocument:
		return documentAttachment(m.Document), true

	case *tg.MessageMediaWebPage:
		return Attachment{Kind: KindWebPage}, true
	case *tg.MessageMediaGeo, *tg.MessageMediaGeoLive, *tg.MessageMediaVenue:
		return Attachment{Kind: KindGeo}, true
	case *tg.MessageMediaContact:
		return Attachment{Kind: KindContact}, true
	case *tg.MessageMediaPoll:
		return Attachment{Kind: KindPoll}, true
	case *tg.MessageMediaEmpty:
		return Attachment{}, false
	default:
		// Stories, dice, invoices, giveaways, paid media and whatever Telegram adds next
		// are named by what they are rather than lumped together as "other".
		return Attachment{Kind: mediaName(media)}, true
	}
}

// photoAttachment describes a photo. One Telegram no longer has keeps its kind and nothing
// else.
func photoAttachment(raw tg.PhotoClass) Attachment {
	attachment := Attachment{Kind: KindPhoto, MimeType: "image/jpeg"}
	if photo, ok := raw.(*tg.Photo); ok {
		attachment.FileID = fmt.Sprint(photo.ID)
		attachment.Width, attachment.Height, attachment.Size = largestPhotoDimensions(photo.Sizes)
	}
	return attachment
}

// documentAttachment describes a document: a file, a video, a voice message, a sticker.
func documentAttachment(raw tg.DocumentClass) Attachment {
	attachment := Attachment{Kind: KindDocument}

	doc, ok := raw.(*tg.Document)
	if !ok {
		return attachment
	}

	attachment.FileID = fmt.Sprint(doc.ID)
	attachment.MimeType = doc.MimeType
	attachment.Size = doc.Size
	attachment.Kind = documentKind(doc)
	attachment.FileName = documentFileName(doc)
	for _, attribute := range doc.Attributes {
		switch a := attribute.(type) {
		case *tg.DocumentAttributeImageSize:
			attachment.Width, attachment.Height = a.W, a.H
		case *tg.DocumentAttributeVideo:
			attachment.Width, attachment.Height, attachment.Duration = a.W, a.H, a.Duration
		case *tg.DocumentAttributeAudio:
			attachment.Duration = float64(a.Duration)
		}
	}

	return attachment
}

// mediaName turns a media type into a kind: "messageMediaPaidMedia" becomes "paid_media".
func mediaName(media tg.MessageMediaClass) string {
	name := strings.TrimPrefix(media.TypeName(), "messageMedia")
	if name == "" || name == media.TypeName() {
		return KindOther
	}
	return snake(name)
}

// largestPhotoDimensions answers the dimensions and size of a photo's largest size.
func largestPhotoDimensions(sizes []tg.PhotoSizeClass) (int, int, int64) {
	width, height, size := 0, 0, int64(0)
	for _, raw := range sizes {
		switch s := raw.(type) {
		case *tg.PhotoSize:
			if s.W*s.H > width*height {
				width, height, size = s.W, s.H, int64(s.Size)
			}
		case *tg.PhotoSizeProgressive:
			if s.W*s.H > width*height {
				width, height = s.W, s.H
				size = 0
				if len(s.Sizes) > 0 {
					size = int64(s.Sizes[len(s.Sizes)-1])
				}
			}
		}
	}
	return width, height, size
}

// LinksOf pulls the hidden addresses out of a message.
//
// Telegram sends offsets in UTF-16 code units, which is neither bytes nor runes, so the text
// is measured the same way before slicing: a message with Cyrillic or an emoji in front of a
// link would otherwise cut in the wrong place.
func LinksOf(text string, entities []tg.MessageEntityClass) []Link {
	if len(entities) == 0 {
		return nil
	}

	units := utf16.Encode([]rune(text))
	var links []Link

	for _, entity := range entities {
		hidden, ok := entity.(*tg.MessageEntityTextURL)
		if !ok {
			continue
		}

		links = append(links, Link{Text: sliceUnits(units, hidden.Offset, hidden.Length), URL: hidden.URL})
	}

	return links
}

func sliceUnits(units []uint16, offset, length int) string {
	if offset < 0 || length <= 0 || offset >= len(units) {
		return ""
	}

	end := offset + length
	if end > len(units) {
		end = len(units)
	}

	return string(utf16.Decode(units[offset:end]))
}

// documentKind reads the kind off the document attributes. Telegram calls a voice
// message, a video, a sticker and a spreadsheet all documents, and the difference is
// in the attributes.
func documentKind(doc *tg.Document) string {
	for _, attribute := range doc.Attributes {
		switch a := attribute.(type) {
		case *tg.DocumentAttributeSticker:
			return KindSticker
		case *tg.DocumentAttributeAnimated:
			return KindAnimation
		case *tg.DocumentAttributeVideo:
			return KindVideo
		case *tg.DocumentAttributeAudio:
			if a.Voice {
				return KindVoice
			}
			return KindAudio
		}
	}

	return KindDocument
}

func documentFileName(doc *tg.Document) string {
	for _, attribute := range doc.Attributes {
		if name, ok := attribute.(*tg.DocumentAttributeFilename); ok {
			return name.FileName
		}
	}

	return ""
}

// serviceName turns a service action into words. The schema name is trimmed to its
// meaning ("messageActionChatAddUser" becomes "chat_add_user") rather than passed
// through, so the output does not read as a leaked internal type.
func serviceName(action tg.MessageActionClass) string {
	name := strings.TrimPrefix(action.TypeName(), "messageAction")
	if name == "" {
		return "unknown"
	}
	return snake(name)
}

// snake turns a schema name into the words of a field: "ChatAddUser" into "chat_add_user".
func snake(name string) string {
	var out strings.Builder
	for i, symbol := range name {
		if symbol >= 'A' && symbol <= 'Z' {
			if i > 0 {
				out.WriteByte('_')
			}
			out.WriteRune(symbol + ('a' - 'A'))
			continue
		}
		out.WriteRune(symbol)
	}

	return out.String()
}
