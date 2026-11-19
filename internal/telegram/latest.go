package telegram

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/tg"
)

// Latest is the newest message of a chat, or of one thread of it: enough to tell whether
// anything came after a point without reading what came.
type Latest struct {
	ID   int       `json:"id"`
	Date time.Time `json:"date"`
}

// LatestOf answers the newest message of each of some chats in a single request
// (messages.getPeerDialogs): the top message Telegram keeps with every dialog, and its date.
// A chat the account cannot name, or one Telegram says nothing about, is left out.
func (u *UserClient) LatestOf(ctx context.Context, chatIDs []int64) (map[int64]Latest, error) {
	if err := u.Wait(ctx); err != nil {
		return nil, err
	}

	peers := make([]tg.InputDialogPeerClass, 0, len(chatIDs))
	for _, chatID := range chatIDs {
		peer, err := u.resolve(ctx, chatID)
		if err != nil {
			continue
		}
		peers = append(peers, &tg.InputDialogPeer{Peer: peer})
	}
	latest := map[int64]Latest{}
	if len(peers) == 0 {
		return latest, nil
	}

	answer, err := u.api().MessagesGetPeerDialogs(ctx, peers)
	if err != nil {
		return nil, fmt.Errorf("reading the latest messages: %w", err)
	}

	// Message identifiers repeat across chats, so a date is found by chat and identifier.
	type at struct {
		chat int64
		id   int
	}
	dates := map[at]int{}
	for _, raw := range answer.Messages {
		var (
			peer     tg.PeerClass
			id, date int
		)
		switch message := raw.(type) {
		case *tg.Message:
			peer, id, date = message.PeerID, message.ID, message.Date
		case *tg.MessageService:
			peer, id, date = message.PeerID, message.ID, message.Date
		default:
			continue
		}
		if chat, err := ChatIDOf(peer); err == nil {
			dates[at{chat, id}] = date
		}
	}

	for _, raw := range answer.Dialogs {
		dialog, ok := raw.(*tg.Dialog)
		if !ok {
			continue
		}
		chat, err := ChatIDOf(dialog.Peer)
		if err != nil {
			continue
		}
		entry := Latest{ID: dialog.TopMessage}
		if date, ok := dates[at{chat, dialog.TopMessage}]; ok {
			entry.Date = time.Unix(int64(date), 0).UTC()
		}
		latest[chat] = entry
	}
	return latest, nil
}

// ThreadLatest answers the newest message of one thread: a history page of one message
// (messages.getReplies), through the same pacing as every paged read. A thread with no
// messages answers a zero Latest.
func (u *UserClient) ThreadLatest(ctx context.Context, chatID int64, threadID int) (Latest, error) {
	if err := u.Wait(ctx); err != nil {
		return Latest{}, err
	}
	peer, err := u.resolve(ctx, chatID)
	if err != nil {
		return Latest{}, err
	}

	answer, err := u.page(ctx, peer, threadID, 0, 0, 0, 1)
	if err != nil {
		return Latest{}, fmt.Errorf("reading the latest message of thread %d of chat %d: %w", threadID, chatID, err)
	}
	messages, err := messagesOf(answer, chatID)
	if err != nil {
		return Latest{}, err
	}
	if len(messages) == 0 {
		return Latest{}, nil
	}
	newest := messages[len(messages)-1]
	return Latest{ID: newest.ID, Date: newest.Date}, nil
}
