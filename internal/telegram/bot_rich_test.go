package telegram

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// botUpdateOf reads one message through the bot's update queue, as Telegram would send it.
func botUpdateOf(t *testing.T, message map[string]any) Message {
	t.Helper()

	with := map[string]any{
		"message_id": 7,
		"date":       1770000000,
		"chat":       map[string]any{"id": 424242, "type": "private", "first_name": "Pavel"},
	}
	for key, value := range message {
		with[key] = value
	}

	fake, client := newBotServer(t)
	fake.answer("getUpdates", []map[string]any{{"update_id": 10, "message": with}})

	messages, err := client.Updates(context.Background(), 0, 0)
	if err != nil || len(messages) != 1 {
		t.Fatalf("Updates: %v, %d messages", err, len(messages))
	}
	return messages[0]
}

type obj = map[string]any

func botParagraph(text any) obj { return obj{"type": "paragraph", "text": text} }

func botItem(label string, text any, more obj) obj {
	item := obj{"label": label, "blocks": []any{botParagraph(text)}}
	for key, value := range more {
		item[key] = value
	}
	return item
}

// A bot reads a rich message as an account does: the same text out of the same blocks.
func TestABotReadsARichMessage(t *testing.T) {
	message := botUpdateOf(t, obj{
		"from": obj{"id": 42, "first_name": "Anna"},
		"rich_message": obj{"blocks": []any{
			botParagraph("Начисления за сентябрь:"),
			obj{"type": "list", "items": []any{
				botItem("1", "Налог с оборота 24 380.55", obj{"value": 1, "type": "1"}),
				botItem("2", "Подоходный 5 000", obj{"value": 2, "type": "1"}),
			}},
		}},
	})

	want := "Начисления за сентябрь:\n\n1. Налог с оборота 24 380.55\n2. Подоходный 5 000"
	if message.Text != want {
		t.Errorf("the text is %q, want %q", message.Text, want)
	}
	if message.NotReadReason != "" || len(message.Links) != 0 || len(message.Attachments) != 0 {
		t.Errorf("a rich message read whole: %+v", message)
	}
	if message.Author.Name != "Anna" || message.UpdateID != 10 {
		t.Errorf("the message is %+v", message)
	}
}

// Rich text comes as a string, a list or an object, nested any way; the words come out in
// order and the addresses go to the links.
func TestABotFlattensRichText(t *testing.T) {
	text := []any{
		"Оплатить ",
		obj{"type": "bold", "text": []any{"до ", obj{"type": "italic", "text": "20 октября"}}},
		" по ",
		obj{"type": "url", "text": obj{"type": "underline", "text": "ссылке"}, "url": "https://example.com/pay"},
		" ",
		obj{"type": "mathematical_expression", "expression": "x^2"},
		obj{"type": "custom_emoji", "custom_emoji_id": "5", "alternative_text": "👍"},
		obj{"type": "anchor", "name": "top"},
		obj{"type": "button", "button": obj{"text": "Открыть", "url": "https://example.com/open"}},
		obj{"type": "button", "button": obj{"text": "Позже", "callback_data": "later"}},
		obj{"type": "date_time", "text": "завтра", "unix_time": 1770000000},
		obj{"type": "something_new", "text": " и новое"},
		nil,
		obj{"type": "something_without_words"},
		42,
	}

	message := botUpdateOf(t, obj{"rich_message": obj{"blocks": []any{botParagraph(text)}}})

	want := "Оплатить до 20 октября по ссылке x^2👍[Открыть][Позже]завтра и новое"
	if message.Text != want {
		t.Errorf("the text is %q, want %q", message.Text, want)
	}
	links := []Link{{Text: "ссылке", URL: "https://example.com/pay"}, {Text: "Открыть", URL: "https://example.com/open"}}
	if len(message.Links) != 2 || message.Links[0] != links[0] || message.Links[1] != links[1] {
		t.Errorf("the links are %+v", message.Links)
	}
	reason := `rich message content left out of the text: text "something_without_words", a text of an unknown form`
	if message.NotReadReason != reason {
		t.Errorf("the reason is %q, want %q", message.NotReadReason, reason)
	}
}

// Every block of the Bot API has the plain form its MTProto counterpart has.
func TestABotFlattensEveryBlock(t *testing.T) {
	caption := obj{"text": "Скан договора", "credit": "бухгалтерия"}

	cases := []struct {
		name  string
		block obj
		want  string
	}{
		{"a heading", obj{"type": "heading", "text": "Итоги", "size": 2}, "Итоги"},
		{"a footer", obj{"type": "footer", "text": "конец"}, "конец"},
		{"code", obj{"type": "pre", "text": "a := 1\n  b := 2", "language": "go"}, "a := 1\n  b := 2"},
		{"a divider", obj{"type": "divider"}, "---"},
		{"an anchor", obj{"type": "anchor", "name": "top"}, ""},
		{"a formula", obj{"type": "mathematical_expression", "expression": "E = mc^2"}, "E = mc^2"},

		{"a plain list", obj{"type": "list", "items": []any{
			botItem("", "выписки", nil),
			botItem("", "инвойсы", obj{"has_checkbox": true}),
			botItem("", "акты", obj{"has_checkbox": true, "is_checked": true}),
		}}, "- выписки\n- [ ] инвойсы\n- [x] акты"},

		{"a list with its own labels", obj{"type": "list", "items": []any{
			botItem("a", "с буквой", obj{"type": "a"}),
			botItem("b)", "со скобкой", nil),
			botItem("•", "с точкой", nil),
		}}, "a. с буквой\nb) со скобкой\n• с точкой"},

		{"a numbered list without labels", obj{"type": "list", "items": []any{
			botItem("", "пятый", obj{"value": 5}),
			obj{"label": "", "blocks": []any{botParagraph("шестой"), obj{"type": "list", "items": []any{botItem("", "внутри", nil)}}}},
		}}, "5. пятый\n6. шестой\n   - внутри"},

		{"a table", obj{"type": "table", "caption": "Налоги", "cells": []any{
			[]any{obj{"text": "Налог", "is_header": true}, obj{"text": "Сумма", "is_header": true}},
			[]any{obj{"text": "Оборот 1%"}, obj{"text": obj{"type": "bold", "text": "24 380.55"}}},
			[]any{obj{"text": "Гербовый"}, obj{}},
		}}, "Налоги\nНалог | Сумма\nОборот 1% | 24 380.55\nГербовый | "},

		{"a quote", obj{"type": "blockquote", "blocks": []any{botParagraph("раз"), botParagraph("два")}, "credit": "Anna"},
			"> раз\n> два\n— Anna"},
		{"a folded quote", obj{"type": "expandable_blockquote", "blocks": []any{botParagraph("длинное")}}, "> длинное"},
		{"a pull quote", obj{"type": "pullquote", "text": "главное", "credit": "Anna"}, "> главное\n— Anna"},
		{"a folded section", obj{"type": "details", "summary": "Подробнее", "blocks": []any{botParagraph("внутри")}},
			"Подробнее\nвнутри"},
		{"a collage", obj{"type": "collage", "blocks": []any{obj{"type": "photo", "caption": caption}},
			"caption": obj{"text": "Все страницы"}}, "Скан договора\nбухгалтерия\nВсе страницы"},
		{"a slideshow", obj{"type": "slideshow", "caption": obj{"text": "Слайды"}}, "Слайды"},
		{"a row of buttons", obj{"type": "buttons", "buttons": []any{
			obj{"text": "Сайт", "url": "https://example.com"},
			obj{"text": "Приложение", "web_app": obj{"url": "https://example.com/app"}},
			obj{"text": "Войти", "login_url": obj{"url": "https://example.com/login"}},
			obj{"text": "Отмена", "callback_data": "no"},
		}}, "[Сайт] [Приложение] [Войти] [Отмена]"},
	}

	for _, c := range cases {
		// Something readable beside the block, so an empty block is not a whole empty message.
		message := botUpdateOf(t, obj{"rich_message": obj{"blocks": []any{botParagraph("до"), c.block}}})

		want := "до"
		if c.want != "" {
			want += "\n\n" + c.want
		}
		if message.Text != want {
			t.Errorf("%s is %q, want %q", c.name, message.Text, want)
		}
		if message.NotReadReason != "" {
			t.Errorf("%s says %q", c.name, message.NotReadReason)
		}
		if c.name == "a row of buttons" && len(message.Links) != 3 {
			t.Errorf("the buttons' links are %+v", message.Links)
		}
	}
}

// The files of a rich message sit inside its blocks; they are listed like any attachment,
// and their captions are part of the text.
func TestABotListsTheFilesOfARichMessage(t *testing.T) {
	file := func(name string, size int) obj {
		return obj{"file_id": "id-" + name, "file_name": name, "mime_type": "application/octet-stream", "file_size": size}
	}

	message := botUpdateOf(t, obj{
		"photo": []any{obj{"file_id": "own", "file_size": 10}},
		"rich_message": obj{"blocks": []any{
			botParagraph("Документы за месяц"),
			obj{"type": "photo", "caption": obj{"text": "Скан"}, "photo": []any{
				obj{"file_id": "small", "file_size": 100}, obj{"file_id": "large", "file_size": 5000},
			}},
			obj{"type": "photo"},
			obj{"type": "document", "document": file("statement.pdf", 120000), "caption": obj{"text": "Выписка", "credit": "банк"}},
			obj{"type": "video", "video": file("clip.mp4", 3)},
			obj{"type": "audio", "audio": file("song.mp3", 4)},
			obj{"type": "animation", "animation": file("loop.gif", 5)},
			obj{"type": "voice_note", "voice_note": file("", 6)},
			obj{"type": "document"},
		}},
	})

	if message.Text != "Документы за месяц\n\nСкан\n\nВыписка\nбанк" {
		t.Errorf("the text is %q", message.Text)
	}

	want := []struct{ kind, id string }{
		{KindPhoto, "own"}, {KindPhoto, "large"}, {KindDocument, "id-statement.pdf"}, {KindVideo, "id-clip.mp4"},
		{KindAudio, "id-song.mp3"}, {KindAnimation, "id-loop.gif"}, {KindVoice, "id-"},
	}
	if len(message.Attachments) != len(want) {
		t.Fatalf("the attachments are %+v", message.Attachments)
	}
	for i, attachment := range want {
		if got := message.Attachments[i]; got.Kind != attachment.kind || got.FileID != attachment.id {
			t.Errorf("attachment %d is %+v, want %+v", i, got, attachment)
		}
	}
	if file := message.Attachments[2]; file.FileName != "statement.pdf" || file.Size != 120000 {
		t.Errorf("the file is %+v", file)
	}
	if message.NotReadReason != "" {
		t.Errorf("the message says %q", message.NotReadReason)
	}
}

// What a bot cannot flatten is named, as it is for an account, and the rest still reads.
func TestABotNamesWhatItLeftOut(t *testing.T) {
	message := botUpdateOf(t, obj{"rich_message": obj{"blocks": []any{
		botParagraph("до"),
		obj{"type": "map", "zoom": 3},
		obj{"type": "hologram"},
		obj{"type": "hologram"},
		obj{"type": strings.Repeat("x", 60)},
		obj{"type": "photo", "caption": "not an object"},
		obj{"type": "buttons", "buttons": []any{"not an object"}},
		botParagraph("после"),
	}}})

	if message.Text != "до\n\n[]\n\nпосле" {
		t.Errorf("the text is %q", message.Text)
	}
	want := `rich message content left out of the text: block "hologram" (2), block "` + strings.Repeat("x", 40) +
		`…", a caption of an unknown form, a button of an unknown form, pageBlockMap`
	if message.NotReadReason != want {
		t.Errorf("the reason is %q, want %q", message.NotReadReason, want)
	}

	// A rich message of nothing but that has no text, and says both things.
	message = botUpdateOf(t, obj{"rich_message": obj{"blocks": []any{obj{"type": "hologram"}}}})
	if message.Text != "" || !strings.Contains(message.NotReadReason, `block "hologram"; nothing readable in this message: fields set: rich_message`) {
		t.Errorf("a message of unknown blocks says %q", message.NotReadReason)
	}
}

// A bot's message with nothing to show says what Telegram sent in it, and one that reads
// fine says nothing. The plain text wins over the blocks, as it does for an account.
func TestABotMessageWithNothingReadableSaysSo(t *testing.T) {
	message := botUpdateOf(t, obj{
		"from":     obj{"id": 42, "first_name": "Anna"},
		"location": obj{"latitude": 40.18, "longitude": 44.51},
	})
	if message.NotReadReason != "nothing readable in this message: fields set: from, location" {
		t.Errorf("a location says %q", message.NotReadReason)
	}

	if message := botUpdateOf(t, nil); message.NotReadReason != "nothing readable in this message: no fields set beyond its id, date and chat" {
		t.Errorf("a bare message says %q", message.NotReadReason)
	}

	for name, readable := range map[string]obj{
		"text":       {"text": "hello"},
		"caption":    {"caption": "the invoice", "document": obj{"file_id": "abc"}},
		"attachment": {"sticker": obj{"file_id": "abc"}},
	} {
		if message := botUpdateOf(t, readable); message.NotReadReason != "" {
			t.Errorf("a message with %s says %q", name, message.NotReadReason)
		}
	}

	both := botUpdateOf(t, obj{"text": "из строки", "rich_message": obj{"blocks": []any{botParagraph("из блоков"), obj{"type": "hologram"}}}})
	if both.Text != "из строки" || both.NotReadReason != "" {
		t.Errorf("a message with both is %q, %q", both.Text, both.NotReadReason)
	}

	// The message a reply points at is read the same way, and a broken message is an error.
	var reply botMessage
	if err := json.Unmarshal([]byte(`{"message_id": 2, "reply_to_message": {"message_id": 1, "poll": {}}}`), &reply); err != nil ||
		len(reply.ReplyToMessage.fields) != 1 || reply.ReplyToMessage.fields[0] != "poll" {
		t.Errorf("a reply: %v, %+v", err, reply.ReplyToMessage)
	}
	if err := json.Unmarshal([]byte(`{"message_id": "seven"}`), &reply); err == nil {
		t.Error("a message with a wrong field decoded")
	}
}
