package telegram

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"github.com/gotd/td/tg"
)

// The Bot API sends a rich message in a field of its own, rich_message, as JSON: blocks
// told apart by "type", and rich text that is a string, a list of rich texts, or an object
// with a "type". It is the same tree an account gets over MTProto under other names, so it
// is turned into the same blocks here and flattened by the same code (rich.go): a bot and
// an account answer a rich message with the same text. Only what the two forms do not
// share is handled on its own: the files of a rich message sit inside its blocks rather
// than beside them, and a list does not say whether it is numbered.

// botRichMessage is the rich_message field of a Bot API message.
type botRichMessage struct {
	Blocks []botRichBlock `json:"blocks"`
}

// botRichBlock is one block of any type; a type uses the fields it has.
type botRichBlock struct {
	Type string `json:"type"`

	Text       json.RawMessage `json:"text"`
	Language   string          `json:"language"`
	Expression string          `json:"expression"`
	Summary    json.RawMessage `json:"summary"`
	Credit     json.RawMessage `json:"credit"`
	// Caption is a rich text under a table and a text with a credit under everything else.
	Caption json.RawMessage `json:"caption"`

	Blocks  []botRichBlock    `json:"blocks"`
	Items   []botRichItem     `json:"items"`
	Cells   [][]botRichCell   `json:"cells"`
	Buttons []json.RawMessage `json:"buttons"`

	Animation *botFile  `json:"animation"`
	Audio     *botFile  `json:"audio"`
	Document  *botFile  `json:"document"`
	Photo     []botFile `json:"photo"`
	Video     *botFile  `json:"video"`
	VoiceNote *botFile  `json:"voice_note"`
}

// botRichItem is one item of a list.
type botRichItem struct {
	Label       string         `json:"label"`
	Blocks      []botRichBlock `json:"blocks"`
	HasCheckbox bool           `json:"has_checkbox"`
	IsChecked   bool           `json:"is_checked"`
	Value       int            `json:"value"`
	Type        string         `json:"type"`
}

type botRichCell struct {
	Text json.RawMessage `json:"text"`
}

// botRichText is a rich text that is an object; a type uses the fields it has.
type botRichText struct {
	Type            string          `json:"type"`
	Text            json.RawMessage `json:"text"`
	URL             string          `json:"url"`
	AlternativeText string          `json:"alternative_text"`
	Expression      string          `json:"expression"`
	Button          json.RawMessage `json:"button"`
}

// botRichButton is a button; only the kinds that lead to an address keep it.
type botRichButton struct {
	Text   json.RawMessage `json:"text"`
	URL    string          `json:"url"`
	WebApp *struct {
		URL string `json:"url"`
	} `json:"web_app"`
	LoginURL *struct {
		URL string `json:"url"`
	} `json:"login_url"`
}

// botRich turns the Bot API's rich content into MTProto's, and collects on the way what
// only it knows: the files inside the blocks, and the kinds it has no counterpart for,
// which go to the same list as the blocks the flattening leaves out.
type botRich struct {
	render      *richRender
	attachments []Attachment
}

// addBotRich puts a bot's rich message into the message, the way addRich does for an
// account's: the files are always listed, the text is taken when the message has none.
func (m *Message) addBotRich(rich *botRichMessage) {
	convert := botRich{render: &richRender{}}
	blocks := convert.blocks(rich.Blocks)

	m.Attachments = append(m.Attachments, convert.attachments...)
	m.addRichText(convert.render, blocks)
}

func (c *botRich) blocks(list []botRichBlock) []tg.PageBlockClass {
	out := make([]tg.PageBlockClass, 0, len(list))
	for _, block := range list {
		out = append(out, c.block(block))
	}
	return out
}

// block turns one block into its MTProto counterpart. A block with a file hands the file
// to the attachments and keeps its caption.
func (c *botRich) block(b botRichBlock) tg.PageBlockClass {
	switch b.Type {
	case "paragraph", "heading", "footer", "thinking":
		return &tg.PageBlockParagraph{Text: c.text(b.Text)}
	case "pre":
		return &tg.PageBlockPreformatted{Text: c.text(b.Text), Language: b.Language}
	case "divider":
		return &tg.PageBlockDivider{}
	case "anchor":
		return &tg.PageBlockAnchor{}
	case "mathematical_expression":
		return &tg.PageBlockMath{Source: b.Expression}
	case "list":
		return c.list(b.Items)
	case "blockquote", "expandable_blockquote":
		return &tg.PageBlockBlockquoteBlocks{Blocks: c.blocks(b.Blocks), Caption: c.text(b.Credit)}
	case "pullquote":
		return &tg.PageBlockPullquote{Text: c.text(b.Text), Caption: c.text(b.Credit)}
	case "collage", "slideshow":
		return &tg.PageBlockCollage{Items: c.blocks(b.Blocks), Caption: c.caption(b.Caption)}
	case "details":
		return &tg.PageBlockDetails{Title: c.text(b.Summary), Blocks: c.blocks(b.Blocks)}
	case "map":
		// Flattened like an account's map: named as left out.
		return &tg.PageBlockMap{}

	case "table":
		table := &tg.PageBlockTable{Title: c.text(b.Caption)}
		for _, cells := range b.Cells {
			row := tg.PageTableRow{}
			for _, cell := range cells {
				row.Cells = append(row.Cells, tg.PageTableCell{Text: c.text(cell.Text)})
			}
			table.Rows = append(table.Rows, row)
		}
		return table

	case "buttons":
		row := &tg.PageBlockButtonRow{}
		for _, raw := range b.Buttons {
			text, kind := c.button(raw)
			row.Buttons = append(row.Buttons, tg.PageButton{Text: text, Type: kind})
		}
		return row

	case "photo":
		if largest, ok := largestBotPhoto(b.Photo); ok {
			c.attachments = append(c.attachments, largest.attachment(KindPhoto))
		}
		return &tg.PageBlockPhoto{Caption: c.caption(b.Caption)}
	case "animation":
		return c.file(b.Animation, KindAnimation, b.Caption)
	case "audio":
		return c.file(b.Audio, KindAudio, b.Caption)
	case "document":
		return c.file(b.Document, KindDocument, b.Caption)
	case "video":
		return c.file(b.Video, KindVideo, b.Caption)
	case "voice_note":
		return c.file(b.VoiceNote, KindVoice, b.Caption)
	}

	c.render.skip("block " + quoteType(b.Type))
	return nil
}

// file lists the file of a block and keeps the block's caption for the text.
func (c *botRich) file(file *botFile, kind string, caption json.RawMessage) tg.PageBlockClass {
	if file != nil {
		c.attachments = append(c.attachments, file.attachment(kind))
	}
	return &tg.PageBlockDocument{Caption: c.caption(caption)}
}

// caption reads what is written under a picture or a file: a text and who it is by.
func (c *botRich) caption(raw json.RawMessage) tg.PageCaption {
	var caption struct {
		Text   json.RawMessage `json:"text"`
		Credit json.RawMessage `json:"credit"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &caption) != nil {
		c.render.skip("a caption of an unknown form")
	}
	return tg.PageCaption{Text: c.text(caption.Text), Credit: c.text(caption.Credit)}
}

// list turns a list into a numbered or a plain one. The Bot API has one kind of list and
// does not say which it is: the items carry a label, and for a numbered list a value and
// the kind of numbering. So a list is numbered when any item says anything of those, and
// the label is then what stands before the item.
func (c *botRich) list(items []botRichItem) tg.PageBlockClass {
	numbered := false
	for _, item := range items {
		if strings.TrimSpace(item.Label) != "" || item.Value != 0 || item.Type != "" {
			numbered = true
		}
	}

	if !numbered {
		list := &tg.PageBlockList{}
		for _, item := range items {
			list.Items = append(list.Items, &tg.PageListItemBlocks{
				Checkbox: item.HasCheckbox, Checked: item.IsChecked, Blocks: c.blocks(item.Blocks),
			})
		}
		return list
	}

	list := &tg.PageBlockOrderedList{}
	for _, item := range items {
		list.Items = append(list.Items, &tg.PageListOrderedItemBlocks{
			Checkbox: item.HasCheckbox, Checked: item.IsChecked,
			Num: item.Label, Value: item.Value, Blocks: c.blocks(item.Blocks),
		})
	}
	return list
}

// button reads a button: its words, and its address when it leads to one.
func (c *botRich) button(raw json.RawMessage) (tg.RichTextClass, tg.InlineButtonTypeClass) {
	var button botRichButton
	if len(raw) > 0 && json.Unmarshal(raw, &button) != nil {
		c.render.skip("a button of an unknown form")
	}

	url := button.URL
	if url == "" && button.WebApp != nil {
		url = button.WebApp.URL
	}
	if url == "" && button.LoginURL != nil {
		url = button.LoginURL.URL
	}
	if url == "" {
		return c.text(button.Text), &tg.InlineButtonTypeCallback{}
	}
	return c.text(button.Text), &tg.InlineButtonTypeURL{URL: url}
}

// text turns a rich text into MTProto's. It comes as a string, as a list of rich texts, or
// as an object; an object that wraps a text is formatting or a kind of mention, and since
// formatting is dropped anyway the text inside stands for it.
func (c *botRich) text(raw json.RawMessage) tg.RichTextClass {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}

	switch raw[0] {
	case '"':
		var plain string
		if json.Unmarshal(raw, &plain) == nil {
			return &tg.TextPlain{Text: plain}
		}
	case '[':
		var parts []json.RawMessage
		if json.Unmarshal(raw, &parts) == nil {
			concat := &tg.TextConcat{}
			for _, part := range parts {
				concat.Texts = append(concat.Texts, c.text(part))
			}
			return concat
		}
	case '{':
		var object botRichText
		if json.Unmarshal(raw, &object) == nil {
			return c.object(object)
		}
	}

	c.render.skip("a text of an unknown form")
	return nil
}

func (c *botRich) object(object botRichText) tg.RichTextClass {
	switch object.Type {
	case "url":
		return &tg.TextURL{Text: c.text(object.Text), URL: object.URL}
	case "custom_emoji":
		return &tg.TextCustomEmoji{Alt: object.AlternativeText}
	case "mathematical_expression":
		return &tg.TextMath{Source: object.Expression}
	case "button":
		text, kind := c.button(object.Button)
		return &tg.TextButton{Text: text, Type: kind}
	case "anchor":
		// A place to jump to, with nothing to read.
		return nil
	}

	if len(object.Text) > 0 {
		return c.text(object.Text)
	}
	c.render.skip("text " + quoteType(object.Type))
	return nil
}

// quoteType writes a type name Telegram sent for a note: quoted, and cut if it is long,
// since it is whatever the JSON said.
func quoteType(name string) string {
	if cut := []rune(name); len(cut) > 40 {
		name = string(cut[:40]) + "…"
	}
	return `"` + name + `"`
}

// UnmarshalJSON reads the fields this server knows and remembers the names of all the
// fields Telegram sent, so that a message with nothing readable in it can say what it was
// made of.
func (m *botMessage) UnmarshalJSON(data []byte) error {
	type plain botMessage
	if err := json.Unmarshal(data, (*plain)(m)); err != nil {
		return err
	}

	var all map[string]json.RawMessage
	// What decoded into the message decodes into a map; a null leaves both empty.
	_ = json.Unmarshal(data, &all)

	m.fields = m.fields[:0]
	for name := range all {
		switch name {
		case "message_id", "date", "chat":
			// Always there, and say nothing about what the message carries.
			continue
		}
		m.fields = append(m.fields, name)
	}
	sort.Strings(m.fields)
	return nil
}

// nothingReadable explains a bot's message with no text and no attachment by the fields
// Telegram sent: a location, a poll, people joining, or a kind of content that is new.
func (m *botMessage) nothingReadable() string {
	if len(m.fields) == 0 {
		return "nothing readable in this message: no fields set beyond its id, date and chat"
	}
	return "nothing readable in this message: fields set: " + strings.Join(m.fields, ", ")
}
