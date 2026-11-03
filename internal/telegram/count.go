package telegram

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/gotd/td/tg"
)

// CountRange is the part of a chat, or of one thread of it, that Count counts: messages
// after MinID, or from Since on when there is no MinID, and before Before when it is set.
type CountRange struct {
	ThreadID int
	MinID    int
	Since    time.Time
	Before   time.Time
}

// Counting without reading.
//
// A search with an empty query answers the size of the whole chat whatever its bounds, so
// it cannot count part of one. A history page can: one of a single message answers, with
// the total, offset_id_offset, the position of that message in the whole history. The
// documentation leaves open from which end and from what base that position counts, so
// every count also asks where the newest message stands (a page at an offset past every
// identifier), and the distance between the two positions is the number of messages
// newer than the one found, whichever way Telegram counts.

// ErrNoPosition says Telegram answered a page without the position of its message, which
// leaves nothing to count with.
var ErrNoPosition = fmt.Errorf("telegram gave no position to count from")

// position is where one history page of a single message stands.
type position struct {
	count  int
	offset int
	known  bool
	// empty says no message is at or before the offset: everything is newer.
	empty bool
}

// newer answers how many messages are newer than the one at p, given where the newest
// one stands.
func (p position) newer(newest position) (int, error) {
	if p.empty {
		return newest.count, nil
	}
	if !p.known || !newest.known {
		return 0, ErrNoPosition
	}
	if p.offset > newest.offset {
		return p.offset - newest.offset, nil
	}
	return newest.offset - p.offset, nil
}

// Count answers how many messages a part of a chat holds, without reading them: two or
// three history pages of one message each, through the same pacing as every paged read.
func (u *UserClient) Count(ctx context.Context, chatID int64, part CountRange) (int, error) {
	if err := u.Wait(ctx); err != nil {
		return 0, err
	}

	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return 0, err
	}

	at := func(offsetID int, date time.Time) (position, error) {
		pos, err := u.position(ctx, peer, part.ThreadID, offsetID, date)
		if err != nil {
			return position{}, fmt.Errorf("counting messages of chat %d: %w", chatID, err)
		}
		return pos, nil
	}

	newest, err := at(math.MaxInt32, time.Time{})
	if err != nil {
		return 0, err
	}
	if newest.empty {
		return 0, nil
	}

	// From the lower bound: the messages newer than the last one before it.
	total := newest.count
	switch {
	case part.MinID > 0:
		lower, err := at(part.MinID+1, time.Time{})
		if err != nil {
			return 0, err
		}
		if total, err = lower.newer(newest); err != nil {
			return 0, err
		}
	case !part.Since.IsZero():
		lower, err := at(0, part.Since)
		if err != nil {
			return 0, err
		}
		if total, err = lower.newer(newest); err != nil {
			return 0, err
		}
	}

	// Less those from the upper bound on.
	if !part.Before.IsZero() {
		upper, err := at(0, part.Before)
		if err != nil {
			return 0, err
		}
		past, err := upper.newer(newest)
		if err != nil {
			return 0, err
		}
		total = max(total-past, 0)
	}
	return total, nil
}

// position asks for one message: the newest one before offsetID, or before date, in the
// chat or in one thread of it.
func (u *UserClient) position(ctx context.Context, peer tg.InputPeerClass, threadID, offsetID int, date time.Time) (position, error) {
	offsetDate := 0
	if !date.IsZero() {
		offsetDate = int(date.Unix())
	}

	var (
		result tg.MessagesMessagesClass
		err    error
	)
	if threadID > 0 {
		result, err = u.api().MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{
			Peer: peer, MsgID: threadID, OffsetID: offsetID, OffsetDate: offsetDate, Limit: 1,
		})
	} else {
		result, err = u.api().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer: peer, OffsetID: offsetID, OffsetDate: offsetDate, Limit: 1,
		})
	}
	if err != nil {
		return position{}, err
	}

	switch page := result.(type) {
	case *tg.MessagesMessagesSlice:
		offset, known := page.GetOffsetIDOffset()
		return position{count: page.Count, offset: offset, known: known, empty: len(page.Messages) == 0}, nil
	case *tg.MessagesChannelMessages:
		offset, known := page.GetOffsetIDOffset()
		return position{count: page.Count, offset: offset, known: known, empty: len(page.Messages) == 0}, nil
	case *tg.MessagesMessages:
		// The whole history fit in one message or none: no position, but none needed
		// when there is nothing.
		return position{count: len(page.Messages), empty: len(page.Messages) == 0}, nil
	default:
		return position{}, fmt.Errorf("telegram answered %T", result)
	}
}
