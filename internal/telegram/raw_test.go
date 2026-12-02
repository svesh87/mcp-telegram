package telegram

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
)

// The raw view is the message as gotd holds it: constructors named, nothing interpreted,
// and the binary fields down to their length.
func TestRawShowsTheMessageAsItCame(t *testing.T) {
	message := &tg.Message{
		ID:      736263,
		Date:    1_700_000_000,
		Out:     true,
		PeerID:  &tg.PeerChannel{ChannelID: 1111111111},
		Message: "",
		Media: &tg.MessageMediaPhoto{Photo: &tg.Photo{
			ID:            9,
			AccessHash:    1234567890123456789,
			FileReference: []byte("a file reference of 29 bytes!"),
			Sizes: []tg.PhotoSizeClass{
				&tg.PhotoStrippedSize{Type: "i", Bytes: []byte{1, 2, 3, 4}},
				&tg.PhotoSize{Type: "x", W: 800, H: 600, Size: 5000},
			},
		}},
		RichMessage: tg.RichMessage{
			Part: true,
			Blocks: []tg.PageBlockClass{
				&tg.PageBlockParagraph{Text: &tg.TextBold{Text: &tg.TextPlain{Text: "Начисления"}}},
				&tg.PageBlockTable{Rows: []tg.PageTableRow{{Cells: []tg.PageTableCell{{Text: &tg.TextPlain{Text: "1%"}}}}}},
			},
		},
	}
	message.SetFlags()
	client := wired(t, &fakeInvoker{t: t, byID: []tg.MessageClass{message}})

	raw, err := client.Raw(context.Background(), ChannelChatID(1111111111), 736263)
	if err != nil {
		t.Fatalf("Raw: %v", err)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("the raw message does not encode: %v", err)
	}
	text := string(encoded)

	for _, want := range []string{
		`"@type":"message"`,
		`"ID":736263`,
		`"Out":true`,
		`"PeerID":{"@type":"peerChannel","ChannelID":1111111111}`,
		`"@type":"messageMediaPhoto"`,
		`"AccessHash":1234567890123456789`,
		`"FileReference":{"bytes":29}`,
		`{"@type":"photoStrippedSize","Bytes":{"bytes":4},"Type":"i"}`,
		`"RichMessage":{"@type":"richMessage","Blocks":[{"@type":"pageBlockParagraph","Text":{"@type":"textBold","Text":{"@type":"textPlain","Text":"Начисления"}}}`,
		`"Rows":[{"@type":"pageTableRow","Cells":[{"@type":"pageTableCell","Text":{"@type":"textPlain","Text":"1%"}}]}]`,
		`"Part":true`,
		`"Flags2":`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the raw message lacks %s:\n%s", want, text)
		}
	}
	// Empty fields are left out, and no binary content travels.
	for _, gone := range []string{`"Message"`, `"Entities"`, `"EditDate"`, "AQIDBA", "YSBmaWxl"} {
		if strings.Contains(text, gone) {
			t.Errorf("the raw message carries %s:\n%s", gone, text)
		}
	}
}

func TestRawOfAMessageThatIsNotThere(t *testing.T) {
	chat := ChannelChatID(1111111111)

	for name, answer := range map[string][]tg.MessageClass{
		"no answer":       nil,
		"an empty one":    {&tg.MessageEmpty{ID: 5}},
		"another message": {&tg.Message{ID: 6, PeerID: &tg.PeerChannel{ChannelID: 1111111111}}},
	} {
		client := wired(t, &fakeInvoker{t: t, byID: answer})
		if _, err := client.Raw(context.Background(), chat, 5); err == nil || !strings.Contains(err.Error(), "message 5 is not in chat") {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A service message is a message too.
	client := wired(t, &fakeInvoker{t: t, byID: []tg.MessageClass{
		&tg.MessageService{ID: 5, PeerID: &tg.PeerChannel{ChannelID: 1111111111}, Action: &tg.MessageActionPinMessage{}},
	}})
	raw, err := client.Raw(context.Background(), chat, 5)
	if encoded, _ := json.Marshal(raw); err != nil || !strings.Contains(string(encoded), `"Action":{"@type":"messageActionPinMessage"}`) {
		t.Errorf("a service message: %v, %s", err, encoded)
	}

	// Failures on the way come back as they are.
	if _, err := broken(testClient()).Raw(context.Background(), chat, 5); err == nil {
		t.Error("an account that is down answered")
	}
	if _, err := wired(t, &fakeInvoker{t: t}).Raw(context.Background(), 999, 5); err == nil {
		t.Error("a chat the account does not know was read")
	}
	failing := wired(t, &fakeInvoker{t: t, fail: errDown})
	if _, err := failing.Raw(context.Background(), chat, 5); err == nil || !strings.Contains(err.Error(), "reading message 5") {
		t.Errorf("a failed request: %v", err)
	}
}

// Values of every plain kind pass through, and one of a kind the schema has none of is
// named rather than dropped.
func TestRawValues(t *testing.T) {
	var nothing *tg.Message
	value := struct {
		Flag    bool
		Ratio   float64
		Count   uint8
		Fixed   [2]byte
		Empty   []tg.MessageClass
		Hidden  *tg.Message
		private int
		Odd     map[string]int
	}{Flag: true, Ratio: 1.5, Count: 7, Fixed: [2]byte{1, 2}, Empty: []tg.MessageClass{}, Hidden: nothing, private: 1,
		Odd: map[string]int{"a": 1}}

	encoded, err := json.Marshal(rawValue(reflect.ValueOf(value)))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"Count":7,"Empty":[],"Fixed":{"bytes":2},"Flag":true,"Odd":"a value of type map[string]int","Ratio":1.5}`
	if string(encoded) != want {
		t.Errorf("the values are %s, want %s", encoded, want)
	}

	if rawValue(reflect.ValueOf(nothing)) != nil {
		t.Error("a nil pointer is something")
	}
}
