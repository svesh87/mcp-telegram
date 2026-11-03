package telegram

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/gotd/td/tg"
)

// A read from a point onwards (since a date, or after a message) with a cap is a read
// forward: the first N messages after that point, in order, and a way to ask for the next
// N. Walking back from the newest message and keeping the last N would hand over the N
// newest instead, which is not what a reader catching up from a point wants, and would
// read everything newer on the way.
//
// Telegram pages forward with a negative add_offset: offset_id names where to start, and
// add_offset = -limit asks for the messages newer than it. Whether the message at
// offset_id itself comes back is not something to rely on, so the cursor is the last
// message already handed over and everything up to it is dropped.

// HistoryPage is one read of a chat.
type HistoryPage struct {
	Messages []Message
	// Forward says the read went forward from since or min_id.
	Forward bool
	// HasMore says a forward read stopped at its cap with more messages after it: read
	// again with min_id set to the last message's identifier.
	HasMore bool
}

// forwardRead says whether a read goes forward: from a point, with a cap.
func forwardRead(opts HistoryOptions) bool {
	return opts.Limit > 0 && (opts.MinID > 0 || !opts.Since.IsZero())
}

// page asks for one page of a chat or of one thread of it.
func (u *UserClient) page(ctx context.Context, peer tg.InputPeerClass, thread, offsetID, offsetDate, addOffset, limit int) (
	tg.MessagesMessagesClass, error,
) {
	if thread > 0 {
		return u.api().MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{
			Peer: peer, MsgID: thread, OffsetID: offsetID, OffsetDate: offsetDate, AddOffset: addOffset, Limit: limit,
		})
	}
	return u.api().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer: peer, OffsetID: offsetID, OffsetDate: offsetDate, AddOffset: addOffset, Limit: limit,
	})
}

// messagesOf reads one page, oldest first.
func messagesOf(answer tg.MessagesMessagesClass, chatID int64) ([]Message, error) {
	modified, ok := answer.AsModified()
	if !ok {
		return nil, fmt.Errorf("reading chat %d: Telegram answered with nothing to read", chatID)
	}
	messages := ConvertMessages(modified.GetMessages(), chatID, NewEntities(modified.GetUsers(), modified.GetChats()))
	sort.Slice(messages, func(i, j int) bool { return messages[i].ID < messages[j].ID })
	return messages, nil
}

// readForward reads the first opts.Limit messages after since or min_id, oldest first.
func (u *UserClient) readForward(ctx context.Context, peer tg.InputPeerClass, chatID int64, opts HistoryOptions) (HistoryPage, error) {
	result := HistoryPage{Forward: true}

	// The cursor is the last message before the reading starts. After a message it is
	// that message; since a date it is the newest message older than the date, which
	// offset_date finds in one request.
	cursor := opts.MinID
	if cursor == 0 {
		answer, err := u.page(ctx, peer, opts.ThreadID, 0, int(opts.Since.Unix()), 0, 1)
		if err != nil {
			return result, fmt.Errorf("reading chat %d: %w", chatID, err)
		}
		before, err := messagesOf(answer, chatID)
		if err != nil {
			return result, err
		}
		if len(before) > 0 {
			cursor = before[len(before)-1].ID
		}
	}

	for len(result.Messages) < opts.Limit {
		// Telegram reads offset_id 0 as "the newest", so the very start of a chat is
		// asked for from the first message instead.
		offset := max(cursor, 1)
		answer, err := u.page(ctx, peer, opts.ThreadID, offset, 0, -historyBatch, historyBatch)
		if err != nil {
			var flood *FloodWaitError
			if errors.As(err, &flood) && len(result.Messages) > 0 {
				last := result.Messages[len(result.Messages)-1].ID
				return result, &Incomplete{Reason: flood.Error(), NextMinID: last}
			}
			return result, fmt.Errorf("reading chat %d: %w", chatID, err)
		}

		page, err := messagesOf(answer, chatID)
		if err != nil {
			return result, err
		}

		fresh := 0
		for _, message := range page {
			if message.ID <= cursor {
				continue
			}
			fresh++
			if !opts.Since.IsZero() && message.Date.Before(opts.Since) {
				continue
			}
			if len(result.Messages) == opts.Limit {
				result.HasMore = true
				break
			}
			u.markOutgoing(&message)
			if opts.ThreadID > 0 && message.ThreadID == 0 {
				message.ThreadID = opts.ThreadID
			}
			u.link(&message)
			result.Messages = append(result.Messages, message)
		}

		if fresh == 0 {
			// Nothing after the cursor: the read has reached the newest message.
			return result, nil
		}
		cursor = page[len(page)-1].ID
		if len(result.Messages) == opts.Limit && !result.HasMore {
			// The cap was reached exactly at the end of a page; one look further says
			// whether anything follows.
			result.HasMore = len(page) >= historyBatch && u.anyAfter(ctx, peer, opts.ThreadID, cursor, chatID)
		}
	}

	return result, nil
}

// anyAfter says whether a chat has a message after the given one.
func (u *UserClient) anyAfter(ctx context.Context, peer tg.InputPeerClass, thread, after int, chatID int64) bool {
	answer, err := u.page(ctx, peer, thread, after, 0, -2, 2)
	if err != nil {
		return false
	}
	page, err := messagesOf(answer, chatID)
	if err != nil {
		return false
	}
	for _, message := range page {
		if message.ID > after {
			return true
		}
	}
	return false
}
