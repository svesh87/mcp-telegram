package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gotd/td/tg"
)

// A rich message is a message whose content is a tree of blocks, the way an Instant View
// page is built: paragraphs, headings, lists, tables, quotes. Telegram keeps that tree in
// the message's rich_message field and leaves the plain string empty, so a reader of the
// string alone gets a message with an author, a date and nothing said.
//
// The blocks are flattened here into the plain text every caller already reads: a
// paragraph or a heading is a line of its own, an ordered list is lines "1. …", an
// unordered one lines "- …", a table is its rows with the cells joined by " | ", a quote
// is lines behind "> ", code stays as it is. Formatting (bold, italic and the like) is
// dropped; the addresses behind linked words go to Links, as they do for an ordinary
// message. A block this server has no words for is named in NotReadReason instead of vanishing.

// richPartNote marks a rich message Telegram sent only a part of.
const richPartNote = "only a part of this rich message came with the read"

// richOf answers the rich content of a message, if it has any. The flag is what Telegram
// sets; the content is looked at as well, so a message built in memory counts too.
func richOf(m *tg.Message) (tg.RichMessage, bool) {
	if rich, ok := m.GetRichMessage(); ok {
		return rich, true
	}
	return m.RichMessage, !m.RichMessage.Zero()
}

// addRich puts a rich message's content into the message. Its photos and files are always
// listed. Its text is taken only when the plain string is empty: where Telegram sends
// both, the string is the one every client shows.
func (m *Message) addRich(rich tg.RichMessage) {
	for _, photo := range rich.Photos {
		if _, gone := photo.(*tg.PhotoEmpty); !gone {
			m.Attachments = append(m.Attachments, photoAttachment(photo))
		}
	}
	for _, document := range rich.Documents {
		if _, gone := document.(*tg.DocumentEmpty); !gone {
			m.Attachments = append(m.Attachments, documentAttachment(document))
		}
	}

	if m.addRichText(&richRender{}, rich.Blocks) && rich.Part {
		m.partial = true
		m.note(richPartNote)
	}
}

// addRichText makes the message's text out of blocks, unless it already has one, and
// answers whether it did. An account and a bot both end up here: the Bot API's blocks are
// turned into the same ones first (bot_rich.go), and render carries what that left out.
func (m *Message) addRichText(render *richRender, blocks []tg.PageBlockClass) bool {
	if m.Text != "" {
		return false
	}

	m.Text = render.blocks(blocks, "\n\n")
	m.Links = append(m.Links, render.links...)
	if len(render.skipped) > 0 {
		m.note("rich message content left out of the text: " + render.skippedNames())
	}
	return true
}

// nothingReadable explains a message with no text and no attachment: which constructor it
// is and which of its fields Telegram filled, which is what tells a restricted message
// from a kind of content this server does not know yet.
func nothingReadable(m *tg.Message) string {
	// The flags of a decoded message are already set; setting them on a copy makes a
	// message built in memory answer the same way.
	filled := *m
	filled.SetFlags()

	var names []string
	for _, field := range filled.TypeInfo().Fields {
		switch field.SchemaName {
		case "id", "peer_id", "date", "message":
			// Always there, and say nothing about what the message carries.
			continue
		}
		if !field.Null {
			names = append(names, field.SchemaName)
		}
	}

	note := "nothing readable in this message: constructor " + m.TypeName()
	if len(names) == 0 {
		return note + ", no optional fields set"
	}
	return note + ", fields set: " + strings.Join(names, ", ")
}

// richRender flattens rich content and keeps what it met on the way.
type richRender struct {
	// links are the addresses behind linked words.
	links []Link
	// skipped names the kinds of blocks and texts left out, in the order met, and counts
	// how many of each.
	skipped []string
	counts  map[string]int
}

func (r *richRender) skip(name string) {
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	if r.counts[name] == 0 {
		r.skipped = append(r.skipped, name)
	}
	r.counts[name]++
}

// skippedNames lists what was left out: "pageBlockMap, pageBlockUnsupported (2)".
func (r *richRender) skippedNames() string {
	names := make([]string, 0, len(r.skipped))
	for _, name := range r.skipped {
		if count := r.counts[name]; count > 1 {
			name = fmt.Sprintf("%s (%d)", name, count)
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// linked remembers the address behind words and answers the words. A link with no words
// shows its address, and one whose words are the address is not repeated in Links.
func (r *richRender) linked(words, url string) string {
	switch {
	case url == "":
		return words
	case words == "":
		return url
	case words != url:
		r.links = append(r.links, Link{Text: words, URL: url})
	}
	return words
}

// inline flattens a tree of rich text into the words it shows.
func (r *richRender) inline(text tg.RichTextClass) string {
	switch t := text.(type) {
	case nil:
		return ""
	case *tg.TextEmpty:
		return ""
	case *tg.TextPlain:
		return t.Text
	case *tg.TextConcat:
		var out strings.Builder
		for _, part := range t.Texts {
			out.WriteString(r.inline(part))
		}
		return out.String()
	case *tg.TextURL:
		return r.linked(r.inline(t.Text), t.URL)
	case *tg.TextMath:
		return t.Source
	case *tg.TextCustomEmoji:
		return t.Alt
	case *tg.TextImage:
		return "[image]"
	case *tg.TextButton:
		return "[" + r.linked(r.inline(t.Text), buttonURL(t.Type)) + "]"
	}

	// Everything else that wraps one text is formatting or a kind of mention: bold, italic,
	// a spoiler, a hashtag, a date. The words inside are what a reader wants.
	if wrapper, ok := text.(interface{ GetText() tg.RichTextClass }); ok {
		return r.inline(wrapper.GetText())
	}

	r.skip(text.TypeName())
	return ""
}

// buttonURL answers where a button leads, for the kinds that lead somewhere.
func buttonURL(kind tg.InlineButtonTypeClass) string {
	if link, ok := kind.(interface{ GetURL() string }); ok {
		return link.GetURL()
	}
	return ""
}

// blocks flattens blocks one under another. Top-level blocks are set apart by an empty
// line; blocks inside a list item or a quote follow each other directly.
func (r *richRender) blocks(list []tg.PageBlockClass, separator string) string {
	parts := make([]string, 0, len(list))
	for _, block := range list {
		if text := r.block(block); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, separator)
}

// block flattens one block.
func (r *richRender) block(block tg.PageBlockClass) string {
	switch b := block.(type) {
	case nil:
		return ""
	case *tg.PageBlockPreformatted:
		return r.inline(b.Text)
	case *tg.PageBlockDivider:
		return "---"
	case *tg.PageBlockAnchor:
		// A place to jump to, with nothing to read.
		return ""
	case *tg.PageBlockMath:
		return b.Source
	case *tg.PageBlockAuthorDate:
		return r.inline(b.Author)

	case *tg.PageBlockList:
		lines := make([]string, 0, len(b.Items))
		for _, item := range b.Items {
			lines = append(lines, r.listItem(item))
		}
		return strings.Join(lines, "\n")
	case *tg.PageBlockOrderedList:
		return r.orderedList(b)

	case *tg.PageBlockBlockquote:
		return quoted(r.inline(b.Text), r.inline(b.Caption))
	case *tg.PageBlockPullquote:
		return quoted(r.inline(b.Text), r.inline(b.Caption))
	case *tg.PageBlockBlockquoteBlocks:
		return quoted(r.blocks(b.Blocks, "\n"), r.inline(b.Caption))
	case *tg.PageBlockDetails:
		return lines(r.inline(b.Title), r.blocks(b.Blocks, "\n"))

	case *tg.PageBlockTable:
		rows := []string{r.inline(b.Title)}
		for _, row := range b.Rows {
			cells := make([]string, 0, len(row.Cells))
			for _, cell := range row.Cells {
				cells = append(cells, r.inline(cell.Text))
			}
			rows = append(rows, strings.Join(cells, " | "))
		}
		return lines(rows...)

	// The picture or the file itself is listed among the attachments; what the block adds
	// to the text is its caption.
	case *tg.PageBlockPhoto:
		return r.caption(b.Caption)
	case *tg.PageBlockVideo:
		return r.caption(b.Caption)
	case *tg.PageBlockAudio:
		return r.caption(b.Caption)
	case *tg.PageBlockDocument:
		return r.caption(b.Caption)
	case *tg.PageBlockCover:
		return r.block(b.Cover)
	case *tg.PageBlockCollage:
		return lines(r.blocks(b.Items, "\n"), r.caption(b.Caption))
	case *tg.PageBlockSlideshow:
		return lines(r.blocks(b.Items, "\n"), r.caption(b.Caption))

	case *tg.PageBlockButtonRow:
		buttons := make([]string, 0, len(b.Buttons))
		for _, button := range b.Buttons {
			buttons = append(buttons, "["+r.linked(r.inline(button.Text), buttonURL(button.Type))+"]")
		}
		return strings.Join(buttons, " ")
	}

	// A paragraph, a title, a heading of any level, a footer: one text, one line.
	if single, ok := block.(interface{ GetText() tg.RichTextClass }); ok {
		return r.inline(single.GetText())
	}

	// Unsupported blocks, maps, embedded pages and whatever Telegram adds next.
	r.skip(block.TypeName())
	return ""
}

// caption flattens what is written under a picture or a file.
func (r *richRender) caption(caption tg.PageCaption) string {
	return lines(r.inline(caption.Text), r.inline(caption.Credit))
}

// listItem flattens one item of an unordered list.
func (r *richRender) listItem(item tg.PageListItemClass) string {
	switch i := item.(type) {
	case *tg.PageListItemText:
		return bullet("-", i.Checkbox, i.Checked, r.inline(i.Text))
	case *tg.PageListItemBlocks:
		return bullet("-", i.Checkbox, i.Checked, r.blocks(i.Blocks, "\n"))
	default:
		r.skip(item.TypeName())
		return "-"
	}
}

// orderedList flattens a numbered list. An item is numbered by what Telegram says about
// it, its label or its value, and by counting from the list's start otherwise.
func (r *richRender) orderedList(list *tg.PageBlockOrderedList) string {
	next, step := 1, 1
	if list.Reversed {
		next, step = len(list.Items), -1
	}
	if list.Start != 0 {
		next = list.Start
	}

	out := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		var (
			label             string
			value             int
			checkbox, checked bool
			body              string
		)
		switch i := item.(type) {
		case *tg.PageListOrderedItemText:
			label, value, checkbox, checked, body = i.Num, i.Value, i.Checkbox, i.Checked, r.inline(i.Text)
		case *tg.PageListOrderedItemBlocks:
			label, value, checkbox, checked, body = i.Num, i.Value, i.Checkbox, i.Checked, r.blocks(i.Blocks, "\n")
		default:
			r.skip(item.TypeName())
		}

		if value != 0 {
			next = value
		}
		label = strings.TrimSpace(label)
		if label == "" {
			label = strconv.Itoa(next)
		}
		// "1" and "IV" get their dot; "1.", "a)" and a bullet are complete as they are.
		if last, _ := utf8.DecodeLastRuneInString(label); unicode.IsLetter(last) || unicode.IsDigit(last) {
			label += "."
		}
		next += step

		out = append(out, bullet(label, checkbox, checked, body))
	}
	return strings.Join(out, "\n")
}

// bullet writes a list item behind its marker. The lines after the first are indented
// under the text, so what is nested in an item stays visibly inside it.
func bullet(marker string, checkbox, checked bool, body string) string {
	switch {
	case checkbox && checked:
		marker += " [x]"
	case checkbox:
		marker += " [ ]"
	}

	indent := strings.Repeat(" ", len([]rune(marker))+1)
	return strings.TrimRight(marker+" "+strings.ReplaceAll(body, "\n", "\n"+indent), " ")
}

// quoted writes a quote: every line behind "> ", and who said it under a dash.
func quoted(text, caption string) string {
	if text != "" {
		text = "> " + strings.ReplaceAll(text, "\n", "\n> ")
	}
	if caption != "" {
		caption = "— " + caption
	}
	return lines(text, caption)
}

// lines joins the parts that are not empty, one per line.
func lines(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "\n")
}

// completeRich reads the rest of the rich messages that came in part. Telegram may send
// only the start of a long rich message with a history page and hands the whole of it over
// by messages.getRichMessage, one message a request; those requests are paced like the
// pages themselves. A message whose rest could not be read keeps the part it has and says
// so in NotReadReason. Once Telegram asks to wait, the remaining ones are left as they are rather
// than asked for against its word.
func (u *UserClient) completeRich(ctx context.Context, peer tg.InputPeerClass, messages []Message) {
	stopped := ""
	for i := range messages {
		message := &messages[i]
		if !message.partial {
			continue
		}

		reason := stopped
		if reason == "" {
			full, err := u.richMessage(ctx, peer, message.ChatID, message.ID)
			if err == nil {
				message.Text, message.Links, message.Attachments = full.Text, full.Links, full.Attachments
				message.NotReadReason, message.partial = full.NotReadReason, false
				continue
			}

			reason = err.Error()
			var flood *FloodWaitError
			if errors.As(err, &flood) {
				stopped = reason
			}
		}

		message.NotReadReason = strings.Replace(message.NotReadReason, richPartNote,
			richPartNote+", and reading the rest failed: "+reason, 1)
	}
}

// richMessage reads one rich message whole.
func (u *UserClient) richMessage(ctx context.Context, peer tg.InputPeerClass, chatID int64, messageID int) (Message, error) {
	answer, err := u.api().MessagesGetRichMessage(ctx, &tg.MessagesGetRichMessageRequest{Peer: peer, ID: messageID})
	if err != nil {
		return Message{}, err
	}

	modified, ok := answer.AsModified()
	if !ok {
		return Message{}, errors.New("Telegram answered with nothing to read")
	}

	for _, raw := range modified.GetMessages() {
		if raw.GetID() != messageID {
			continue
		}
		message, ok := ConvertMessage(raw, chatID, NewEntities(modified.GetUsers(), modified.GetChats()))
		if !ok {
			break
		}
		if message.partial {
			return Message{}, errors.New("Telegram answered with a part of it again")
		}
		return message, nil
	}

	return Message{}, errors.New("Telegram did not answer with the message")
}
