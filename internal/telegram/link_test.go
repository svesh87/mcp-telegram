package telegram

import (
	"context"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Every form a chat reaches the owner in: copied from a client's "copy link", typed from
// memory, or the identifier itself.
func TestParseChatRef(t *testing.T) {
	cases := []struct {
		raw  string
		want ChatRef
	}{
		{"-1001234567890", ChatRef{Kind: RefID, ID: -1001234567890}},
		{" 42 ", ChatRef{Kind: RefID, ID: 42}},
		{"@durov", ChatRef{Kind: RefUsername, Username: "durov"}},
		{"t.me/durov", ChatRef{Kind: RefUsername, Username: "durov"}},
		{"https://t.me/durov", ChatRef{Kind: RefUsername, Username: "durov"}},
		{"HTTPS://www.T.me/durov/", ChatRef{Kind: RefUsername, Username: "durov"}},
		{"http://telegram.me/durov", ChatRef{Kind: RefUsername, Username: "durov"}},
		{"https://t.me/durov/55", ChatRef{Kind: RefUsername, Username: "durov", Message: 55}},
		{"https://t.me/durov/55?single", ChatRef{Kind: RefUsername, Username: "durov", Message: 55}},
		{"https://t.me/s/durov", ChatRef{Kind: RefUsername, Username: "durov"}},
		{"https://t.me/c/1234567890/55", ChatRef{Kind: RefID, ID: -1001234567890, Message: 55}},
		{"t.me/c/1234567890", ChatRef{Kind: RefID, ID: -1001234567890}},
		{"https://t.me/+AbCdEfGh12345", ChatRef{Kind: RefInvite, Invite: "AbCdEfGh12345"}},
		{"https://t.me/joinchat/AbCdEfGh12345", ChatRef{Kind: RefInvite, Invite: "AbCdEfGh12345"}},
		{"t.me/durov#top", ChatRef{Kind: RefUsername, Username: "durov"}},
	}

	for _, c := range cases {
		got, err := ParseChatRef(c.raw)
		if err != nil {
			t.Errorf("%q: %v", c.raw, err)
			continue
		}
		if got != c.want {
			t.Errorf("%q = %+v, want %+v", c.raw, got, c.want)
		}
	}
}

func TestParseChatRefRefusals(t *testing.T) {
	for _, raw := range []string{
		"", "   ", "0", "@", "@ab", "@has space", "accounting",
		"https://example.com/durov", "t.me/", "t.me/c/abc/5", "t.me/c/0",
		"t.me/c/99999999999999999999", "t.me/+short", "t.me/joinchat/no", "t.me/1abc",
	} {
		if got, err := ParseChatRef(raw); err == nil {
			t.Errorf("%q was taken for %+v", raw, got)
		}
	}
}

func TestResolveByUsername(t *testing.T) {
	invoker := &fakeInvoker{
		t:        t,
		resolved: &tg.PeerChannel{ChannelID: 2222222222},
		chats:    []tg.ChatClass{&tg.Channel{ID: 2222222222, AccessHash: 9, Title: "news", Username: "news"}},
	}
	client := wired(t, invoker)

	chat, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefUsername, Username: "news"})
	if err != nil {
		t.Fatalf("ResolveChat: %v", err)
	}
	if chat.ID != ChannelChatID(2222222222) || chat.Title != "news" || chat.Kind != ChatKindChannel {
		t.Errorf("resolved to %+v", chat)
	}
	// The peer is now known, so the chat can be read without a second lookup.
	if _, ok := client.cache.peer(chat.ID); !ok {
		t.Error("the resolved chat was not kept")
	}
}

func TestResolveByUsernameFailures(t *testing.T) {
	invoker := &fakeInvoker{t: t, resolveErr: tgerr.New(400, "USERNAME_NOT_OCCUPIED")}
	client := wired(t, invoker)

	_, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefUsername, Username: "nobody"})
	if err == nil || !strings.Contains(err.Error(), "nobody on Telegram") {
		t.Errorf("an unknown username: %v", err)
	}

	invoker.resolveErr = errDown
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefUsername, Username: "x_y_z"}); err == nil {
		t.Error("a failed lookup resolved")
	}

	// Telegram names a peer but does not describe it.
	invoker.resolveErr = nil
	invoker.resolved = &tg.PeerChannel{ChannelID: 5}
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefUsername, Username: "ghost"}); err == nil {
		t.Error("a peer without a description resolved")
	}

	invoker.resolved = nil
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefUsername, Username: "ghost"}); err == nil {
		t.Error("an answer without a peer resolved")
	}
}

// An invite link is only looked at. A chat the account is in is named; one it is not in
// is refused, never joined.
func TestResolveByInvite(t *testing.T) {
	invoker := &fakeInvoker{
		t:      t,
		invite: &tg.ChatInviteAlready{Chat: &tg.Channel{ID: 3333333333, AccessHash: 1, Title: "family", Megagroup: true}},
	}
	client := wired(t, invoker)

	chat, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefInvite, Invite: "AbCdEfGh12345"})
	if err != nil {
		t.Fatalf("ResolveChat: %v", err)
	}
	if chat.ID != ChannelChatID(3333333333) || chat.Kind != ChatKindGroup {
		t.Errorf("resolved to %+v", chat)
	}

	for name, answer := range map[string]tg.ChatInviteClass{
		"not a member": &tg.ChatInvite{Title: "secret"},
		"a peek":       &tg.ChatInvitePeek{Chat: &tg.Channel{ID: 4, Title: "peek"}},
	} {
		invoker.invite = answer
		_, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefInvite, Invite: "AbCdEfGh12345"})
		if err == nil || !strings.Contains(err.Error(), "does not join") {
			t.Errorf("%s: %v", name, err)
		}
	}

	invoker.invite = &tg.ChatInviteAlready{Chat: &tg.ChatForbidden{ID: 5}}
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefInvite, Invite: "AbCdEfGh12345"}); err == nil {
		t.Error("a forbidden chat resolved")
	}

	invoker.inviteErr = tgerr.New(400, "INVITE_HASH_EXPIRED")
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefInvite, Invite: "AbCdEfGh12345"}); err == nil ||
		!strings.Contains(err.Error(), "expired") {
		t.Errorf("an expired invite: %v", err)
	}

	invoker.inviteErr = errDown
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefInvite, Invite: "AbCdEfGh12345"}); err == nil {
		t.Error("a failed invite lookup resolved")
	}
}

func TestResolveByID(t *testing.T) {
	client := wired(t, &fakeInvoker{t: t})

	chat, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefID, ID: ChannelChatID(1111111111)})
	if err != nil || chat.Title != "accounting" {
		t.Errorf("ResolveChat = (%+v, %v)", chat, err)
	}

	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefKind(9)}); err == nil {
		t.Error("an unknown reference resolved")
	}
}

func TestDialogsComeInTelegramsOrder(t *testing.T) {
	invoker := &fakeInvoker{
		t:     t,
		users: []tg.UserClass{&tg.User{ID: 42, AccessHash: 7, FirstName: "Anna"}},
		chats: []tg.ChatClass{&tg.Chat{ID: 100, Title: "small group"}},
		dialogs: []tg.DialogClass{
			&tg.Dialog{Peer: &tg.PeerChat{ChatID: 100}},
			&tg.Dialog{Peer: &tg.PeerUser{UserID: 42}},
		},
	}

	client := ready(testClient())
	client.raw = tg.NewClient(invoker)
	if err := client.loadDialogs(context.Background()); err != nil {
		t.Fatal(err)
	}

	dialogs, err := client.Dialogs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(dialogs) != 2 || dialogs[0].ID != GroupChatID(100) || dialogs[1].Title != "Anna" {
		t.Errorf("dialogs are %+v", dialogs)
	}
}

func TestBotResolveChat(t *testing.T) {
	fake, client := newBotServer(t)
	fake.answer("getChat", map[string]any{"id": -1001, "type": "channel", "title": "news", "username": "news"})

	chat, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefUsername, Username: "news"})
	if err != nil || chat.ID != -1001 || chat.Kind != ChatKindChannel {
		t.Errorf("by username = (%+v, %v)", chat, err)
	}
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefID, ID: -1001}); err != nil {
		t.Errorf("by id: %v", err)
	}

	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefInvite, Invite: "x"}); err == nil {
		t.Error("a bot opened an invite link")
	}

	fake.refuse("getChat", "Bad Request: chat not found")
	if _, err := client.ResolveChat(context.Background(), ChatRef{Kind: RefID, ID: -5}); err == nil ||
		!strings.Contains(err.Error(), "cannot see") {
		t.Errorf("a chat the bot is not in: %v", err)
	}
}
