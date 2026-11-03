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

// fakeChat answers history requests the way Telegram pages a chat of messages 1..count, one
// an hour from a start date. Paging forward includes the message at offset_id, so the
// reader has to drop it itself.
type fakeChat struct {
	t     *testing.T
	count int
	start time.Time
	// floodAfter makes requests fail with a flood wait after this many.
	floodAfter int
	calls      int
	replies    []int
}

func (c *fakeChat) dateOf(id int) time.Time { return c.start.Add(time.Duration(id) * time.Hour) }

func (c *fakeChat) message(id int) tg.MessageClass {
	return &tg.Message{ID: id, Date: int(c.dateOf(id).Unix()), Message: "m", PeerID: &tg.PeerChannel{ChannelID: 1111111111}}
}

func (c *fakeChat) answer(offsetID, offsetDate, addOffset, limit int, output bin.Decoder) error {
	var ids []int
	switch {
	case offsetDate > 0:
		// The newest messages older than the date, newest first.
		for id := c.count; id >= 1 && len(ids) < limit; id-- {
			if c.dateOf(id).Unix() < int64(offsetDate) {
				ids = append(ids, id)
			}
		}
	case addOffset < 0:
		// The messages from offset_id on, the oldest of them, handed over newest first.
		var newer []int
		for id := max(offsetID, 1); id <= c.count && len(newer) < limit; id++ {
			newer = append(newer, id)
		}
		for i := len(newer) - 1; i >= 0; i-- {
			ids = append(ids, newer[i])
		}
	default:
		c.t.Fatalf("an unexpected page: offset_id %d, offset_date %d, add_offset %d", offsetID, offsetDate, addOffset)
	}

	messages := make([]tg.MessageClass, 0, len(ids))
	for _, id := range ids {
		messages = append(messages, c.message(id))
	}
	box, ok := output.(*tg.MessagesMessagesBox)
	if !ok {
		c.t.Fatalf("a history request wants %T", output)
	}
	box.Messages = &tg.MessagesMessagesSlice{Count: c.count, Messages: messages}
	return nil
}

func (c *fakeChat) Invoke(_ context.Context, input bin.Encoder, output bin.Decoder) error {
	c.calls++
	if c.floodAfter > 0 && c.calls > c.floodAfter {
		return &FloodWaitError{Method: "messages.getHistory", Wait: 300 * time.Second}
	}

	switch request := input.(type) {
	case *tg.MessagesGetHistoryRequest:
		return c.answer(request.OffsetID, request.OffsetDate, request.AddOffset, request.Limit, output)
	case *tg.MessagesGetRepliesRequest:
		c.replies = append(c.replies, request.MsgID)
		return c.answer(request.OffsetID, request.OffsetDate, request.AddOffset, request.Limit, output)
	default:
		c.t.Fatalf("nothing here answers %T", input)
		return nil
	}
}

func forwardClient(t *testing.T, chat *fakeChat) *UserClient {
	t.Helper()
	client := wired(t, &fakeInvoker{t: t})
	client.raw = tg.NewClient(chat)
	return client
}

func idsOf(messages []Message) (first, last int) {
	if len(messages) == 0 {
		return 0, 0
	}
	return messages[0].ID, messages[len(messages)-1].ID
}

// "Since a date, at most N" is the first N after the date, oldest first, not the newest N:
// the case of a reader catching up from where it was.
func TestReadForwardSinceADate(t *testing.T) {
	chat := &fakeChat{t: t, count: 1000, start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	client := forwardClient(t, chat)

	since := chat.dateOf(300)
	page, err := client.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{Since: since, Limit: 150})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	first, last := idsOf(page.Messages)
	if !page.Forward || len(page.Messages) != 150 || first != 300 || last != 449 || !page.HasMore {
		t.Fatalf("read %d messages %d..%d, forward %v, more %v", len(page.Messages), first, last, page.Forward, page.HasMore)
	}
	for i := 1; i < len(page.Messages); i++ {
		if page.Messages[i].ID != page.Messages[i-1].ID+1 {
			t.Fatalf("the read skips or repeats at %d", page.Messages[i].ID)
		}
	}
	if page.Messages[0].Link == "" {
		t.Error("the messages have no links")
	}
}

// After a message, read on to the end over several pages: nothing is missed, nothing comes
// twice, and the end says there is no more.
func TestReadForwardToTheEnd(t *testing.T) {
	chat := &fakeChat{t: t, count: 450, start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	client := forwardClient(t, chat)

	page, err := client.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{MinID: 100, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	first, last := idsOf(page.Messages)
	if len(page.Messages) != 350 || first != 101 || last != 450 || page.HasMore {
		t.Errorf("read %d messages %d..%d, more %v", len(page.Messages), first, last, page.HasMore)
	}

	// Exactly at the end of a page the next page decides whether more follows.
	page, _ = client.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{MinID: 249, Limit: 100})
	if len(page.Messages) != 100 || !page.HasMore {
		t.Errorf("a cap at the end of a full page: %d messages, more %v", len(page.Messages), page.HasMore)
	}
	page, _ = client.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{MinID: 350, Limit: 100})
	if len(page.Messages) != 100 || page.HasMore {
		t.Errorf("a cap at the very end: %d messages, more %v", len(page.Messages), page.HasMore)
	}
}

// A date before the first message reads from the first message.
func TestReadForwardFromTheStart(t *testing.T) {
	chat := &fakeChat{t: t, count: 30, start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	client := forwardClient(t, chat)

	page, err := client.Read(context.Background(), ChannelChatID(1111111111),
		HistoryOptions{Since: chat.start.Add(-time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if first, _ := idsOf(page.Messages); first != 1 || len(page.Messages) != 10 || !page.HasMore {
		t.Errorf("read %d messages from %d, more %v", len(page.Messages), first, page.HasMore)
	}
}

// A thread reads forward the same way, through its replies.
func TestReadForwardInAThread(t *testing.T) {
	chat := &fakeChat{t: t, count: 50, start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	client := forwardClient(t, chat)

	page, err := client.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{MinID: 10, Limit: 5, ThreadID: 8})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.replies) == 0 || chat.replies[0] != 8 || len(page.Messages) != 5 || page.Messages[0].ThreadID != 8 {
		t.Errorf("read %+v through replies to %v", page.Messages, chat.replies)
	}
}

// A read Telegram cuts short hands over what it read and the last one, to go on from.
func TestReadForwardCutShort(t *testing.T) {
	chat := &fakeChat{t: t, count: 1000, start: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), floodAfter: 2}
	client := forwardClient(t, chat)

	page, err := client.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{MinID: 1, Limit: 500})
	var incomplete *Incomplete
	if !errors.As(err, &incomplete) || incomplete.NextMinID != 199 || len(page.Messages) != 198 {
		t.Errorf("Read = (%d messages, %v)", len(page.Messages), err)
	}

	broken := forwardClient(t, &fakeChat{t: t, count: 10, start: chat.start})
	broken.raw = tg.NewClient(InvokerFunc(func(context.Context, bin.Encoder, bin.Decoder) error { return errDown }))
	if _, err := broken.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{Since: chat.start, Limit: 5}); !errors.Is(err, errDown) {
		t.Errorf("a failed first look: %v", err)
	}
	if _, err := broken.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{MinID: 3, Limit: 5}); !errors.Is(err, errDown) {
		t.Errorf("a failed page: %v", err)
	}
}

// Without a point, or without a cap, the read goes back from the newest message as before.
func TestReadBackStaysAsItWas(t *testing.T) {
	invoker := &fakeInvoker{t: t, pages: [][]tg.MessageClass{{chatMessage(9, time.Now(), "latest"), chatMessage(8, time.Now(), "before")}}}
	client := wired(t, invoker)

	page, err := client.Read(context.Background(), ChannelChatID(1111111111), HistoryOptions{Limit: 1})
	if err != nil || page.Forward || len(page.Messages) != 1 || page.Messages[0].ID != 9 {
		t.Errorf("a latest read: %+v, %v", page, err)
	}

	if _, err := broken(testClient()).Read(context.Background(), 1, HistoryOptions{MinID: 1, Limit: 1}); !errors.Is(err, errDown) {
		t.Errorf("a broken account: %v", err)
	}
	if _, err := ready(testClient()).Read(context.Background(), ChannelChatID(42), HistoryOptions{MinID: 1, Limit: 1}); err == nil ||
		!strings.Contains(err.Error(), "dialogs") {
		t.Errorf("an unknown chat: %v", err)
	}
	if _, err := messagesOf(&tg.MessagesMessagesNotModified{}, 1); err == nil {
		t.Error("an unreadable page was read")
	}
}
