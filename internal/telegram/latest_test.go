package telegram

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

// The newest message of every chat a feed list asks about comes in one request: the top
// message of each dialog, with its date found by chat and identifier, since identifiers
// repeat across chats.
func TestLatestOf(t *testing.T) {
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	invoker := &fakeInvoker{t: t,
		peerDialogs: []tg.DialogClass{
			&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 1111111111}, TopMessage: 70},
			&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 2222222222}, TopMessage: 70},
			&tg.DialogFolder{},
		},
		peerMessages: []tg.MessageClass{
			&tg.Message{ID: 70, Date: int(at.Unix()), PeerID: &tg.PeerChannel{ChannelID: 1111111111}},
			&tg.MessageService{ID: 70, Date: int(at.Add(time.Hour).Unix()), PeerID: &tg.PeerChannel{ChannelID: 2222222222}},
			&tg.MessageEmpty{ID: 1},
		},
	}
	client := wired(t, invoker)
	client.cache.addChats([]tg.ChatClass{&tg.Channel{ID: 2222222222, AccessHash: 8, Title: "visas", Megagroup: true}})

	latest, err := client.LatestOf(context.Background(), []int64{ChannelChatID(1111111111), ChannelChatID(2222222222), ChannelChatID(5)})
	if err != nil {
		t.Fatal(err)
	}
	if got := latest[ChannelChatID(1111111111)]; got.ID != 70 || !got.Date.Equal(at) {
		t.Errorf("the first chat's newest is %+v", got)
	}
	if got := latest[ChannelChatID(2222222222)]; got.ID != 70 || !got.Date.Equal(at.Add(time.Hour)) {
		t.Errorf("the second chat's newest is %+v", got)
	}
	// The unknown chat is not asked about, and is left out.
	if _, ok := latest[ChannelChatID(5)]; ok || invoker.peersAsked != 2 {
		t.Errorf("asked about %d peers: %+v", invoker.peersAsked, latest)
	}
	if calls := countCalls(invoker.calls, "getPeerDialogs"); calls != 1 {
		t.Errorf("%d requests for the latest messages", calls)
	}

	// Nothing to ask about is no request.
	before := len(invoker.calls)
	if latest, err := client.LatestOf(context.Background(), nil); err != nil || len(latest) != 0 || len(invoker.calls) != before {
		t.Errorf("an empty ask = (%v, %v)", latest, err)
	}

	invoker.fail = errDown
	if _, err := client.LatestOf(context.Background(), []int64{ChannelChatID(1111111111)}); !errors.Is(err, errDown) {
		t.Errorf("a failed request: %v", err)
	}
	if _, err := broken(testClient()).LatestOf(context.Background(), []int64{1}); !errors.Is(err, errDown) {
		t.Errorf("a broken account: %v", err)
	}
}

// The newest message of a thread is one page of one message of its replies.
func TestThreadLatest(t *testing.T) {
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	invoker := &fakeInvoker{t: t, pages: [][]tg.MessageClass{{chatMessage(90, at, "newest")}, {}}}
	client := wired(t, invoker)

	latest, err := client.ThreadLatest(context.Background(), ChannelChatID(1111111111), 8)
	if err != nil || latest.ID != 90 || !latest.Date.Equal(at) {
		t.Errorf("ThreadLatest = (%+v, %v)", latest, err)
	}
	if len(invoker.repliesTo) != 1 || invoker.repliesTo[0] != 8 {
		t.Errorf("the replies asked were of %v", invoker.repliesTo)
	}

	// An empty thread has no newest message.
	if latest, err := client.ThreadLatest(context.Background(), ChannelChatID(1111111111), 8); err != nil || latest.ID != 0 {
		t.Errorf("an empty thread = (%+v, %v)", latest, err)
	}

	invoker.fail = errDown
	if _, err := client.ThreadLatest(context.Background(), ChannelChatID(1111111111), 8); !errors.Is(err, errDown) {
		t.Errorf("a failed request: %v", err)
	}
	if _, err := broken(testClient()).ThreadLatest(context.Background(), 1, 8); !errors.Is(err, errDown) {
		t.Errorf("a broken account: %v", err)
	}
	if _, err := ready(testClient()).ThreadLatest(context.Background(), ChannelChatID(5), 8); err == nil {
		t.Error("an unknown chat was asked")
	}
}

func countCalls(calls []string, name string) int {
	n := 0
	for _, call := range calls {
		if call == name {
			n++
		}
	}
	return n
}
