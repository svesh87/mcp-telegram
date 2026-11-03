package telegram

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

// pagedChat plays a chat as Telegram pages it, one message at a time: the newest message
// before offset_id or before offset_date, and its position counted the way given.
type pagedChat struct {
	ids   []int // oldest first
	dates []int
	// fromOldest counts positions from the oldest message; base is where counting starts.
	fromOldest bool
	base       int
	noOffset   bool
	channel    bool
}

func (h *pagedChat) page(offsetID, offsetDate int) tg.MessagesMessagesClass {
	found := -1
	for i := len(h.ids) - 1; i >= 0; i-- {
		if (offsetID == 0 || h.ids[i] < offsetID) && (offsetDate == 0 || h.dates[i] < offsetDate) {
			found = i
			break
		}
	}
	var messages []tg.MessageClass
	offset := 0
	if found >= 0 {
		messages = []tg.MessageClass{&tg.Message{ID: h.ids[found], Date: h.dates[found]}}
		offset = len(h.ids) - 1 - found + h.base
		if h.fromOldest {
			offset = found + h.base
		}
	}
	if h.channel {
		page := &tg.MessagesChannelMessages{Count: len(h.ids), Messages: messages}
		if !h.noOffset {
			page.SetOffsetIDOffset(offset)
		}
		return page
	}
	page := &tg.MessagesMessagesSlice{Count: len(h.ids), Messages: messages}
	if !h.noOffset {
		page.SetOffsetIDOffset(offset)
	}
	return page
}

func count(t *testing.T, invoker *fakeInvoker, part CountRange) (int, error) {
	t.Helper()
	return wired(t, invoker).Count(context.Background(), ChannelChatID(1111111111), part)
}

// The count is the distance between two positions, so it comes out the same whichever
// end Telegram counts from and from whatever base.
func TestCount(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	// Messages 101..110 on days 1..10 at noon.
	chat := &pagedChat{}
	for i := 0; i < 10; i++ {
		chat.ids = append(chat.ids, 101+i)
		chat.dates = append(chat.dates, int(day(1+i).Add(12*time.Hour).Unix()))
	}

	cases := []struct {
		part CountRange
		want int
	}{
		{CountRange{}, 10},
		{CountRange{MinID: 104}, 6},
		{CountRange{MinID: 110}, 0},
		{CountRange{MinID: 50}, 10},
		{CountRange{Since: day(4)}, 7},
		{CountRange{Since: day(1)}, 10},
		{CountRange{Since: day(4), Before: day(7)}, 3},
		{CountRange{MinID: 104, Before: day(7)}, 2},
		{CountRange{Before: day(1)}, 0},
		{CountRange{MinID: 108, Before: day(3)}, 0},
	}
	for _, way := range []struct {
		fromOldest     bool
		base           int
		channel, topic bool
	}{{false, 0, true, false}, {false, 1, false, true}, {true, 0, true, true}, {true, 1, false, false}} {
		chat.fromOldest, chat.base, chat.channel = way.fromOldest, way.base, way.channel
		invoker := &fakeInvoker{t: t, positions: chat.page}
		for _, c := range cases {
			part := c.part
			if way.topic {
				part.ThreadID = 8
			}
			got, err := count(t, invoker, part)
			if err != nil || got != c.want {
				t.Errorf("%+v counted %+v as %d, %v; want %d", way, part, got, err, c.want)
			}
		}
		if way.topic && len(invoker.repliesTo) == 0 {
			t.Error("a topic was not counted through its replies")
		}
	}

	// No position: nothing to count a part with; the whole chat needs none.
	chat.noOffset = true
	for _, part := range []CountRange{{MinID: 104}, {Since: day(2)}, {Before: day(2)}} {
		if _, err := count(t, &fakeInvoker{t: t, positions: chat.page}, part); !errors.Is(err, ErrNoPosition) {
			t.Errorf("%+v counted without a position: %v", part, err)
		}
	}
	if got, err := count(t, &fakeInvoker{t: t, positions: chat.page}, CountRange{}); err != nil || got != 10 {
		t.Errorf("a whole chat without a position: %d, %v", got, err)
	}
	chat.noOffset = false

	empty := &pagedChat{}
	if got, err := count(t, &fakeInvoker{t: t, positions: empty.page}, CountRange{MinID: 5}); err != nil || got != 0 {
		t.Errorf("an empty chat: %d, %v", got, err)
	}

	// A small chat answered whole has no positions.
	whole := func(int, int) tg.MessagesMessagesClass {
		return &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.Message{ID: 1}}}
	}
	if _, err := count(t, &fakeInvoker{t: t, positions: whole}, CountRange{Since: day(1)}); err == nil {
		t.Error("a whole answer counted a part")
	}

	// Any page that fails fails the count.
	for _, part := range []CountRange{{}, {MinID: 103}, {Since: day(2)}, {Before: day(2)}} {
		calls := 0
		failing := func(offsetID, offsetDate int) tg.MessagesMessagesClass {
			calls++
			if calls > 1 || part == (CountRange{}) {
				return &tg.MessagesMessagesNotModified{}
			}
			return chat.page(offsetID, offsetDate)
		}
		if _, err := count(t, &fakeInvoker{t: t, positions: failing}, part); err == nil {
			t.Errorf("a failed page for %+v counted", part)
		}
	}
	if _, err := count(t, &fakeInvoker{t: t, fail: errors.New("down")}, CountRange{}); err == nil {
		t.Error("a failed request counted")
	}

	if _, err := wired(t, &fakeInvoker{t: t, positions: chat.page}).Count(context.Background(), ChannelChatID(999), CountRange{}); err == nil {
		t.Error("a chat the account cannot see was counted")
	}

	signIn := testClient()
	signIn.setState(StateSignIn, nil, time.Time{})
	if _, err := signIn.Count(context.Background(), ChannelChatID(1111111111), CountRange{}); !errors.Is(err, ErrLoginPending) {
		t.Errorf("an account not signed in counted: %v", err)
	}
}
