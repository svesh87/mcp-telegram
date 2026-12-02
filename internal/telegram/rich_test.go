package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

func plainText(text string) *tg.TextPlain { return &tg.TextPlain{Text: text} }

func paragraph(text string) *tg.PageBlockParagraph {
	return &tg.PageBlockParagraph{Text: plainText(text)}
}

// richMessage builds a message whose content is blocks and whose plain string is empty,
// the way Telegram sends a rich message.
func richMessage(id int, blocks ...tg.PageBlockClass) *tg.Message {
	return &tg.Message{
		ID:          id,
		Date:        1_700_000_000,
		PeerID:      &tg.PeerChannel{ChannelID: 1111111111},
		FromID:      &tg.PeerUser{UserID: 42},
		RichMessage: tg.RichMessage{Blocks: blocks},
	}
}

func convertRich(t *testing.T, raw *tg.Message) Message {
	t.Helper()
	message, ok := ConvertMessage(raw, ChannelChatID(1111111111), testEntities())
	if !ok {
		t.Fatal("a rich message was dropped")
	}
	return message
}

// The case this was written for: an accountant's monthly figures sent as a formatted
// numbered list, which came back as an author, a date and no text.
func TestARichMessageBecomesText(t *testing.T) {
	message := convertRich(t, richMessage(736263,
		paragraph("Начисления за сентябрь:"),
		&tg.PageBlockOrderedList{Items: []tg.PageListOrderedItemClass{
			&tg.PageListOrderedItemText{Text: plainText("Налог с оборота 24 380.55")},
			&tg.PageListOrderedItemText{Text: plainText("Подоходный 5 000")},
		}},
	))

	want := "Начисления за сентябрь:\n\n1. Налог с оборота 24 380.55\n2. Подоходный 5 000"
	if message.Text != want {
		t.Errorf("the text is %q, want %q", message.Text, want)
	}
	if message.NotReadReason != "" || len(message.Links) != 0 || message.partial {
		t.Errorf("a rich message read whole says %q, links %v", message.NotReadReason, message.Links)
	}
	if message.Author.Name != "Anna Petrova" {
		t.Errorf("the author is %+v", message.Author)
	}

	// The flag Telegram sets is enough on its own, and a message without either is not rich.
	flagged := &tg.Message{ID: 1, PeerID: &tg.PeerUser{UserID: 42}}
	flagged.SetRichMessage(tg.RichMessage{})
	if _, ok := richOf(flagged); !ok {
		t.Error("a message flagged as rich is not seen as one")
	}
	if _, ok := richOf(&tg.Message{ID: 1, Message: "plain"}); ok {
		t.Error("a plain message is seen as rich")
	}
}

// Rich text is a tree: formatting wraps words, and a run of pieces is a concatenation.
// The words come out in order, and the address behind linked words goes to Links.
func TestRichTextIsFlattened(t *testing.T) {
	tree := &tg.TextConcat{Texts: []tg.RichTextClass{
		plainText("Оплатить "),
		&tg.TextBold{Text: &tg.TextConcat{Texts: []tg.RichTextClass{
			plainText("до "),
			&tg.TextItalic{Text: plainText("20 октября")},
		}}},
		&tg.TextEmpty{},
		plainText(" по "),
		&tg.TextURL{Text: &tg.TextUnderline{Text: plainText("ссылке")}, URL: "https://example.com/pay"},
		plainText(", см. "),
		&tg.TextURL{Text: plainText("https://example.com/rules"), URL: "https://example.com/rules"},
		plainText(" и "),
		&tg.TextURL{Text: &tg.TextEmpty{}, URL: "https://example.com/bare"},
		plainText(" "),
		&tg.TextMath{Source: "x^2"},
		&tg.TextCustomEmoji{DocumentID: 7, Alt: "👍"},
		&tg.TextImage{DocumentID: 8},
		&tg.TextButton{Text: plainText("Открыть"), Type: &tg.InlineButtonTypeURL{URL: "https://example.com/open"}},
		&tg.TextButton{Text: plainText("Позже"), Type: &tg.InlineButtonTypeCallback{}},
		&tg.TextURL{Text: plainText("якорь")},
		nil,
	}}

	message := convertRich(t, richMessage(1, &tg.PageBlockParagraph{Text: tree}))

	want := "Оплатить до 20 октября по ссылке, см. https://example.com/rules и https://example.com/bare " +
		"x^2👍[image][Открыть][Позже]якорь"
	if message.Text != want {
		t.Errorf("the text is %q, want %q", message.Text, want)
	}

	links := []Link{
		{Text: "ссылке", URL: "https://example.com/pay"},
		{Text: "Открыть", URL: "https://example.com/open"},
	}
	if len(message.Links) != len(links) {
		t.Fatalf("the links are %+v", message.Links)
	}
	for i, link := range links {
		if message.Links[i] != link {
			t.Errorf("link %d is %+v, want %+v", i, message.Links[i], link)
		}
	}
	if message.NotReadReason != "" {
		t.Errorf("nothing was left out, and the message says %q", message.NotReadReason)
	}
}

// Every block a message is likely to be made of has a plain form.
func TestRichBlocksHaveAPlainForm(t *testing.T) {
	caption := tg.PageCaption{Text: plainText("Скан договора"), Credit: plainText("бухгалтерия")}

	cases := []struct {
		name  string
		block tg.PageBlockClass
		want  string
	}{
		{"a heading", &tg.PageBlockHeading2{Text: plainText("Итоги")}, "Итоги"},
		{"a title", &tg.PageBlockTitle{Text: &tg.TextBold{Text: plainText("Отчёт")}}, "Отчёт"},
		{"code", &tg.PageBlockPreformatted{Text: plainText("a := 1\n  b := 2"), Language: "go"}, "a := 1\n  b := 2"},
		{"a divider", &tg.PageBlockDivider{}, "---"},
		{"an anchor", &tg.PageBlockAnchor{Name: "top"}, ""},
		{"a formula", &tg.PageBlockMath{Source: "E = mc^2"}, "E = mc^2"},
		{"an author line", &tg.PageBlockAuthorDate{Author: plainText("Anna")}, "Anna"},

		{"an unordered list", &tg.PageBlockList{Items: []tg.PageListItemClass{
			&tg.PageListItemText{Text: plainText("выписки")},
			&tg.PageListItemText{Checkbox: true, Text: plainText("инвойсы")},
			&tg.PageListItemText{Checkbox: true, Checked: true, Text: plainText("акты")},
		}}, "- выписки\n- [ ] инвойсы\n- [x] акты"},

		{"items made of blocks", &tg.PageBlockList{Items: []tg.PageListItemClass{
			&tg.PageListItemBlocks{Blocks: []tg.PageBlockClass{
				paragraph("налоги"),
				&tg.PageBlockOrderedList{Items: []tg.PageListOrderedItemClass{
					&tg.PageListOrderedItemBlocks{Blocks: []tg.PageBlockClass{paragraph("оборот"), paragraph("1%")}},
					&tg.PageListOrderedItemText{Text: plainText("подоходный")},
				}},
			}},
			&tg.PageListItemText{Text: plainText("сроки")},
		}}, "- налоги\n  1. оборот\n     1%\n  2. подоходный\n- сроки"},

		{"a list that starts elsewhere", &tg.PageBlockOrderedList{Start: 5, Items: []tg.PageListOrderedItemClass{
			&tg.PageListOrderedItemText{Text: plainText("пятый")},
			&tg.PageListOrderedItemText{Text: plainText("шестой")},
		}}, "5. пятый\n6. шестой"},

		{"a list counted down", &tg.PageBlockOrderedList{Reversed: true, Items: []tg.PageListOrderedItemClass{
			&tg.PageListOrderedItemText{Text: plainText("второй")},
			&tg.PageListOrderedItemText{Text: plainText("первый")},
		}}, "2. второй\n1. первый"},

		{"items that say their own number", &tg.PageBlockOrderedList{Items: []tg.PageListOrderedItemClass{
			&tg.PageListOrderedItemText{Num: "a)", Text: plainText("с буквой")},
			&tg.PageListOrderedItemText{Num: " 7. ", Text: plainText("с точкой")},
			&tg.PageListOrderedItemText{Num: "IV", Text: plainText("римская")},
			&tg.PageListOrderedItemText{Value: 10, Checkbox: true, Text: plainText("десятый")},
			&tg.PageListOrderedItemText{Text: plainText("следующий")},
		}}, "a) с буквой\n7. с точкой\nIV. римская\n10. [ ] десятый\n11. следующий"},

		{"a table", &tg.PageBlockTable{Title: plainText("Налоги"), Rows: []tg.PageTableRow{
			{Cells: []tg.PageTableCell{{Header: true, Text: plainText("Налог")}, {Header: true, Text: plainText("Сумма")}}},
			{Cells: []tg.PageTableCell{{Text: plainText("Оборот 1%")}, {Text: &tg.TextBold{Text: plainText("24 380.55")}}}},
			{Cells: []tg.PageTableCell{{Text: plainText("Гербовый")}, {}}},
		}}, "Налоги\nНалог | Сумма\nОборот 1% | 24 380.55\nГербовый | "},

		{"a quote", &tg.PageBlockBlockquote{Text: plainText("первая строка\nвторая"), Caption: plainText("Anna")},
			"> первая строка\n> вторая\n— Anna"},
		{"a pull quote", &tg.PageBlockPullquote{Text: plainText("главное")}, "> главное"},
		{"a quote made of blocks", &tg.PageBlockBlockquoteBlocks{Blocks: []tg.PageBlockClass{
			paragraph("раз"), paragraph("два"),
		}}, "> раз\n> два"},
		{"a folded section", &tg.PageBlockDetails{Title: plainText("Подробнее"), Blocks: []tg.PageBlockClass{
			paragraph("внутри"),
		}}, "Подробнее\nвнутри"},

		{"a photo with a caption", &tg.PageBlockPhoto{PhotoID: 1, Caption: caption}, "Скан договора\nбухгалтерия"},
		{"a video with a caption", &tg.PageBlockVideo{VideoID: 1, Caption: caption}, "Скан договора\nбухгалтерия"},
		{"an audio without one", &tg.PageBlockAudio{AudioID: 1}, ""},
		{"a file with a caption", &tg.PageBlockDocument{DocumentID: 1, Caption: tg.PageCaption{Text: plainText("Выписка")}}, "Выписка"},
		{"a cover", &tg.PageBlockCover{Cover: &tg.PageBlockPhoto{PhotoID: 1, Caption: caption}}, "Скан договора\nбухгалтерия"},
		{"a collage", &tg.PageBlockCollage{
			Items:   []tg.PageBlockClass{&tg.PageBlockPhoto{PhotoID: 1}, &tg.PageBlockPhoto{PhotoID: 2, Caption: caption}},
			Caption: tg.PageCaption{Text: plainText("Все страницы")},
		}, "Скан договора\nбухгалтерия\nВсе страницы"},
		{"a slideshow", &tg.PageBlockSlideshow{Caption: tg.PageCaption{Text: plainText("Слайды")}}, "Слайды"},

		{"a row of buttons", &tg.PageBlockButtonRow{Buttons: []tg.PageButton{
			{Text: plainText("Оплатить"), Type: &tg.InlineButtonTypeURL{URL: "https://example.com/pay"}},
			{Text: plainText("Отмена"), Type: &tg.InlineButtonTypeCallback{}},
		}}, "[Оплатить] [Отмена]"},
	}

	for _, c := range cases {
		var render richRender
		if got := render.block(c.block); got != c.want {
			t.Errorf("%s is %q, want %q", c.name, got, c.want)
		}
		if len(render.skipped) != 0 {
			t.Errorf("%s left out %v", c.name, render.skipped)
		}
	}

	// A button that leads somewhere keeps its address.
	var render richRender
	render.block(cases[len(cases)-1].block)
	if len(render.links) != 1 || render.links[0] != (Link{Text: "Оплатить", URL: "https://example.com/pay"}) {
		t.Errorf("the buttons' links are %+v", render.links)
	}

	// Top-level blocks stand apart, and a block with nothing to say leaves no gap.
	message := convertRich(t, richMessage(1,
		&tg.PageBlockHeading1{Text: plainText("Заголовок")}, &tg.PageBlockAnchor{Name: "a"}, nil, paragraph("Текст")))
	if message.Text != "Заголовок\n\nТекст" {
		t.Errorf("the blocks read %q", message.Text)
	}
}

// A block this server has no words for does not break the rest, and is named: what is
// missing, and how many times.
func TestAnUnknownBlockIsNamedNotLost(t *testing.T) {
	message := convertRich(t, richMessage(1,
		paragraph("до"),
		&tg.PageBlockUnsupported{},
		&tg.PageBlockMap{Zoom: 3},
		&tg.PageBlockUnsupported{},
		paragraph("после"),
	))

	if message.Text != "до\n\nпосле" {
		t.Errorf("the text is %q", message.Text)
	}
	want := "rich message content left out of the text: pageBlockUnsupported (2), pageBlockMap"
	if message.NotReadReason != want {
		t.Errorf("the note is %q, want %q", message.NotReadReason, want)
	}

	// With nothing but such blocks there is no text at all, and both things are said.
	message = convertRich(t, richMessage(2, &tg.PageBlockUnsupported{}))
	if message.Text != "" || !strings.Contains(message.NotReadReason, "pageBlockUnsupported") ||
		!strings.Contains(message.NotReadReason, "; nothing readable in this message: constructor message") ||
		!strings.Contains(message.NotReadReason, "rich_message") {
		t.Errorf("a message of unknown blocks says %q", message.NotReadReason)
	}
}

// A message with nothing to show says what it is made of, and a message that reads fine
// says nothing.
func TestAMessageWithNothingReadableSaysSo(t *testing.T) {
	bare := &tg.Message{ID: 5, Date: 1, PeerID: &tg.PeerUser{UserID: 42}}
	message, ok := ConvertMessage(bare, 42, testEntities())
	if !ok || message.NotReadReason != "nothing readable in this message: constructor message, no optional fields set" {
		t.Errorf("a bare message says %q", message.NotReadReason)
	}
	if bare.Flags != 0 || bare.Flags2 != 0 {
		t.Error("explaining a message changed it")
	}

	restricted := &tg.Message{
		ID: 6, Date: 1, Out: true,
		PeerID:            &tg.PeerUser{UserID: 42},
		FromID:            &tg.PeerUser{UserID: 42},
		RestrictionReason: []tg.RestrictionReason{{Platform: "all", Reason: "copyright"}},
		Media:             &tg.MessageMediaEmpty{},
	}
	message, _ = ConvertMessage(restricted, 42, testEntities())
	want := "nothing readable in this message: constructor message, fields set: out, from_id, media, restriction_reason"
	if message.NotReadReason != want {
		t.Errorf("a restricted message says %q, want %q", message.NotReadReason, want)
	}

	for name, readable := range map[string]*tg.Message{
		"text":       {ID: 7, PeerID: &tg.PeerUser{UserID: 42}, Message: "hello"},
		"attachment": {ID: 8, PeerID: &tg.PeerUser{UserID: 42}, Media: &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 1}}},
	} {
		if message, _ := ConvertMessage(readable, 42, testEntities()); message.NotReadReason != "" {
			t.Errorf("a message with %s says %q", name, message.NotReadReason)
		}
	}

	// A service message is explained by its kind, not by this.
	service, _ := ConvertMessage(&tg.MessageService{ID: 9, Action: &tg.MessageActionPinMessage{}}, 42, testEntities())
	if service.NotReadReason != "" {
		t.Errorf("a service message says %q", service.NotReadReason)
	}
}

// Where Telegram sends both the plain string and the blocks, the string is the text.
func TestThePlainStringWinsOverTheBlocks(t *testing.T) {
	raw := richMessage(1, paragraph("из блоков"), &tg.PageBlockUnsupported{})
	raw.Message = "из строки"
	raw.RichMessage.Part = true
	raw.RichMessage.Photos = []tg.PhotoClass{&tg.Photo{ID: 77}}

	message := convertRich(t, raw)
	if message.Text != "из строки" || message.NotReadReason != "" || message.partial {
		t.Errorf("the message is %q, note %q, partial %v", message.Text, message.NotReadReason, message.partial)
	}
	if len(message.Attachments) != 1 || message.Attachments[0].FileID != "77" {
		t.Errorf("the attachments are %+v", message.Attachments)
	}
}

// The pictures and files inside a rich message are listed like any attachment.
func TestRichPhotosAndFilesAreAttachments(t *testing.T) {
	raw := richMessage(1, paragraph("Документы за месяц"))
	raw.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 1}}
	raw.RichMessage.Photos = []tg.PhotoClass{
		&tg.Photo{ID: 2, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", W: 800, H: 600, Size: 5000}}},
		&tg.PhotoEmpty{ID: 3},
	}
	raw.RichMessage.Documents = []tg.DocumentClass{
		&tg.Document{ID: 4, MimeType: "application/pdf", Size: 120_000, Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeFilename{FileName: "statement.pdf"},
		}},
		&tg.DocumentEmpty{ID: 5},
	}

	message := convertRich(t, raw)
	want := []Attachment{
		{Kind: KindPhoto, MimeType: "image/jpeg", FileID: "1"},
		{Kind: KindPhoto, MimeType: "image/jpeg", FileID: "2", Width: 800, Height: 600, Size: 5000},
		{Kind: KindDocument, MimeType: "application/pdf", FileID: "4", FileName: "statement.pdf", Size: 120_000},
	}
	if len(message.Attachments) != len(want) {
		t.Fatalf("the attachments are %+v", message.Attachments)
	}
	for i, attachment := range want {
		if message.Attachments[i] != attachment {
			t.Errorf("attachment %d is %+v, want %+v", i, message.Attachments[i], attachment)
		}
	}

	// A rich message of pictures alone has something to show, so it is not called unreadable.
	onlyPhoto := richMessage(2)
	onlyPhoto.RichMessage.Photos = []tg.PhotoClass{&tg.Photo{ID: 9}}
	if message := convertRich(t, onlyPhoto); message.NotReadReason != "" || len(message.Attachments) != 1 {
		t.Errorf("a rich message of one photo: %+v", message)
	}
}

// partClient wires a client whose rich messages come in part, and whose requests for the
// rest are answered by rest. asked collects the messages asked for.
func partClient(t *testing.T, invoker *fakeInvoker, rest func(id int) (tg.MessagesMessagesClass, error)) (*UserClient, *[]int) {
	t.Helper()

	asked := &[]int{}
	client := wired(t, invoker)
	client.raw = tg.NewClient(InvokerFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		request, ok := input.(*tg.MessagesGetRichMessageRequest)
		if !ok {
			return invoker.Invoke(ctx, input, output)
		}
		if !paged(input) {
			t.Error("the request for the rest of a rich message is not paced")
		}

		*asked = append(*asked, request.ID)
		answer, err := rest(request.ID)
		if err != nil {
			return err
		}
		box, ok := output.(*tg.MessagesMessagesBox)
		if !ok {
			t.Fatalf("getRichMessage wants %T", output)
		}
		box.Messages = answer
		return nil
	}))
	return client, asked
}

func partOf(id int, text string) *tg.Message {
	message := richMessage(id, paragraph(text))
	message.RichMessage.Part = true
	return message
}

// Telegram may send only the start of a long rich message with a page. The rest is read
// within the same read, whichever way the read goes.
func TestARichMessageInPartIsReadWhole(t *testing.T) {
	chat := ChannelChatID(1111111111)
	whole := func(id int) (tg.MessagesMessagesClass, error) {
		full := richMessage(id, paragraph("начало"), paragraph("и продолжение"), &tg.PageBlockParagraph{
			Text: &tg.TextURL{Text: plainText("ссылка"), URL: "https://example.com/full"},
		})
		// Other messages in the answer are passed over.
		return &tg.MessagesMessages{Messages: []tg.MessageClass{chatMessage(id+1, time.Unix(1, 0), "другое"), full}}, nil
	}
	check := func(name string, messages []Message, asked []int) {
		t.Helper()
		if len(asked) != 1 || asked[0] != 10 {
			t.Fatalf("%s: the rest was asked for %v", name, asked)
		}
		var rich Message
		for _, message := range messages {
			if message.ID == 10 {
				rich = message
			}
		}
		if rich.Text != "начало\n\nи продолжение\n\nссылка" || rich.NotReadReason != "" || rich.partial ||
			len(rich.Links) != 1 || rich.Links[0].URL != "https://example.com/full" {
			t.Errorf("%s: the message is %+v", name, rich)
		}
		if rich.Author.Name != "Anna" || rich.Link == "" {
			t.Errorf("%s: reading the rest lost the author or the link: %+v", name, rich)
		}
	}
	users := []tg.UserClass{&tg.User{ID: 42, FirstName: "Anna"}}
	page := func() [][]tg.MessageClass {
		return [][]tg.MessageClass{{chatMessage(11, time.Unix(1_700_000_100, 0), "обычное"), partOf(10, "начало")}}
	}

	client, asked := partClient(t, &fakeInvoker{t: t, users: users, pages: page()}, whole)
	messages, err := client.History(context.Background(), chat, HistoryOptions{})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	check("a read back", messages, *asked)

	client, asked = partClient(t, &fakeInvoker{t: t, users: users, pages: page()}, whole)
	forward, err := client.Read(context.Background(), chat, HistoryOptions{MinID: 5, Limit: 10})
	if err != nil || !forward.Forward {
		t.Fatalf("Read: %v, %+v", err, forward)
	}
	check("a read forward", forward.Messages, *asked)

	client, asked = partClient(t, &fakeInvoker{t: t, users: users, search: page()[0]}, whole)
	found, err := client.Search(context.Background(), chat, "начало", 0, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	check("a search", found, *asked)
}

// When the rest cannot be read, the part that came is handed over and the message says it
// is not whole.
func TestARichMessageWhoseRestFailsKeepsItsPart(t *testing.T) {
	chat := ChannelChatID(1111111111)

	cases := []struct {
		name string
		rest func(id int) (tg.MessagesMessagesClass, error)
		want string
	}{
		{"Telegram refuses", func(int) (tg.MessagesMessagesClass, error) {
			return nil, errors.New("MESSAGE_ID_INVALID")
		}, "MESSAGE_ID_INVALID"},
		{"nothing comes back", func(int) (tg.MessagesMessagesClass, error) {
			return &tg.MessagesMessagesNotModified{}, nil
		}, "nothing to read"},
		{"another message comes back", func(id int) (tg.MessagesMessagesClass, error) {
			return &tg.MessagesMessages{Messages: []tg.MessageClass{chatMessage(id+1, time.Unix(1, 0), "другое")}}, nil
		}, "did not answer with the message"},
		{"the message is gone", func(id int) (tg.MessagesMessagesClass, error) {
			return &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.MessageEmpty{ID: id}}}, nil
		}, "did not answer with the message"},
		{"a part comes back again", func(id int) (tg.MessagesMessagesClass, error) {
			return &tg.MessagesMessages{Messages: []tg.MessageClass{partOf(id, "начало")}}, nil
		}, "a part of it again"},
	}

	for _, c := range cases {
		invoker := &fakeInvoker{t: t, pages: [][]tg.MessageClass{{partOf(10, "начало")}}}
		client, asked := partClient(t, invoker, c.rest)

		messages, err := client.History(context.Background(), chat, HistoryOptions{})
		if err != nil || len(messages) != 1 || len(*asked) != 1 {
			t.Fatalf("%s: %v, %d messages, asked %v", c.name, err, len(messages), *asked)
		}
		message := messages[0]
		if message.Text != "начало" {
			t.Errorf("%s: the part that came is %q", c.name, message.Text)
		}
		if !strings.HasPrefix(message.NotReadReason, richPartNote+", and reading the rest failed: ") ||
			!strings.Contains(message.NotReadReason, c.want) {
			t.Errorf("%s: the note is %q", c.name, message.NotReadReason)
		}
	}
}

// Once Telegram asks to wait, the other partial messages of the read are not asked for:
// they keep their parts and say why.
func TestReadingTheRestStopsAtAFloodWait(t *testing.T) {
	invoker := &fakeInvoker{t: t, pages: [][]tg.MessageClass{{
		partOf(12, "третье"), chatMessage(11, time.Unix(1_700_000_100, 0), "обычное"), partOf(10, "первое"),
	}}}
	client, asked := partClient(t, invoker, func(int) (tg.MessagesMessagesClass, error) {
		return nil, &FloodWaitError{Method: "messages.getRichMessage", Wait: 300 * time.Second}
	})

	messages, err := client.History(context.Background(), ChannelChatID(1111111111), HistoryOptions{})
	if err != nil || len(messages) != 3 {
		t.Fatalf("History: %v, %d messages", err, len(messages))
	}
	if len(*asked) != 1 || (*asked)[0] != 10 {
		t.Errorf("after the wait the rest was still asked for: %v", *asked)
	}
	for _, id := range []int{0, 2} {
		if note := messages[id].NotReadReason; !strings.Contains(note, "wait 300 s") || !strings.HasPrefix(note, richPartNote) {
			t.Errorf("message %d says %q", messages[id].ID, note)
		}
	}
	if messages[1].NotReadReason != "" {
		t.Errorf("an ordinary message says %q", messages[1].NotReadReason)
	}

	// A read with nothing in part asks for nothing.
	client, asked = partClient(t, &fakeInvoker{t: t, pages: [][]tg.MessageClass{{richMessage(10, paragraph("целое"))}}},
		func(int) (tg.MessagesMessagesClass, error) { return nil, errors.New("not expected") })
	if _, err := client.History(context.Background(), ChannelChatID(1111111111), HistoryOptions{}); err != nil || len(*asked) != 0 {
		t.Errorf("a whole rich message: %v, asked %v", err, *asked)
	}
}

// A partial message read by a path that does not fetch the rest still says it is partial.
func TestAPartSaysItIsAPart(t *testing.T) {
	message := convertRich(t, partOf(10, "начало"))
	if message.Text != "начало" || message.NotReadReason != richPartNote || !message.partial {
		t.Errorf("a part is %+v", message)
	}
}
