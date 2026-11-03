package telegram

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// The page takes a chat in whatever form the owner has it at hand: a link copied from a
// Telegram client, an @username, or the identifier itself. Whatever was typed, only the
// identifier it leads to is ever stored: a username can be given away and taken by someone
// else, and the identifier stays with the chat.

// RefKind says what a reference names a chat by.
type RefKind int

// Kinds of reference.
const (
	RefID RefKind = iota
	RefUsername
	RefInvite
)

// ChatRef is a parsed reference to a chat.
type ChatRef struct {
	Kind     RefKind
	ID       int64
	Username string
	Invite   string
	// Thread and Message are what a link points at inside the chat: t.me/name/55 names
	// message 55, t.me/name/8/55 message 55 in topic 8, and ?thread=8 the topic as well.
	// The chat alone is what an access rule is about; these only say where to read.
	Thread  int
	Message int
}

var (
	usernamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{2,31}$`)
	invitePattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	digitsPattern   = regexp.MustCompile(`^[0-9]{1,19}$`)
)

// linkHosts are the domains Telegram's links live on.
var linkHosts = map[string]bool{"t.me": true, "telegram.me": true, "telegram.dog": true}

// ParseChatRef reads a reference: an identifier, @username, t.me/username,
// t.me/username/55, t.me/username/8/55 (message 55 in topic 8), t.me/c/1234567890/55,
// t.me/c/1234567890/8/55, any of them with ?thread=8, t.me/+hash or t.me/joinchat/hash.
func ParseChatRef(raw string) (ChatRef, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ChatRef{}, errors.New("enter a link, an @username or a chat identifier")
	}

	if id, err := strconv.ParseInt(text, 10, 64); err == nil {
		if id == 0 {
			return ChatRef{}, errors.New("0 is not a chat")
		}
		return ChatRef{Kind: RefID, ID: id}, nil
	}

	if name, ok := strings.CutPrefix(text, "@"); ok {
		return username(name, raw)
	}

	link := text
	for _, scheme := range []string{"https://", "http://"} {
		if len(link) > len(scheme) && strings.EqualFold(link[:len(scheme)], scheme) {
			link = link[len(scheme):]
		}
	}
	if len(link) > 4 && strings.EqualFold(link[:4], "www.") {
		link = link[4:]
	}

	host, path, _ := strings.Cut(link, "/")
	if !linkHosts[strings.ToLower(host)] {
		return ChatRef{}, fmt.Errorf("%q is not a Telegram link, an @username or a chat identifier", raw)
	}

	// Of what follows a question mark only the thread matters; a hash is the page's.
	path, query, _ := strings.Cut(path, "?")
	path, _, _ = strings.Cut(path, "#")
	query, _, _ = strings.Cut(query, "#")
	segments := strings.Split(strings.Trim(path, "/"), "/")

	ref, err := chatOfLink(segments, raw)
	if err != nil || ref.Kind == RefInvite {
		return ref, err
	}

	// The numbers after the chat: one is a message, two are a topic and a message.
	rest := segments[1:]
	if segments[0] == "c" || segments[0] == "s" {
		rest = segments[2:]
	}
	numbers := make([]int, 0, len(rest))
	for _, segment := range rest {
		n, err := strconv.Atoi(segment)
		if err != nil || n <= 0 || !digitsPattern.MatchString(segment) {
			return ChatRef{}, fmt.Errorf("%q: after the chat come message numbers", raw)
		}
		numbers = append(numbers, n)
	}
	switch len(numbers) {
	case 0:
	case 1:
		ref.Message = numbers[0]
	case 2:
		ref.Thread, ref.Message = numbers[0], numbers[1]
	default:
		return ChatRef{}, fmt.Errorf("%q has more numbers than a chat, a topic and a message", raw)
	}

	for _, pair := range strings.Split(query, "&") {
		if value, ok := strings.CutPrefix(pair, "thread="); ok {
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				ref.Thread = n
			}
		}
	}

	return ref, nil
}

// chatOfLink reads the chat out of the path of a t.me link.
func chatOfLink(segments []string, raw string) (ChatRef, error) {
	switch {
	case segments[0] == "":
		return ChatRef{}, fmt.Errorf("%q names no chat", raw)

	case strings.HasPrefix(segments[0], "+"):
		return invite(strings.TrimPrefix(segments[0], "+"), raw)

	case segments[0] == "joinchat" && len(segments) > 1:
		return invite(segments[1], raw)

	case segments[0] == "c" && len(segments) > 1:
		// A link to a message in a private supergroup or channel carries the plain
		// channel identifier; a Telegram client shows it with -100 in front.
		if !digitsPattern.MatchString(segments[1]) {
			return ChatRef{}, fmt.Errorf("%q: after /c/ comes the chat's number", raw)
		}
		id, err := strconv.ParseInt(segments[1], 10, 64)
		if err != nil || id == 0 {
			return ChatRef{}, fmt.Errorf("%q: after /c/ comes the chat's number", raw)
		}
		return ChatRef{Kind: RefID, ID: ChannelChatID(id)}, nil

	case segments[0] == "s" && len(segments) > 1:
		// t.me/s/name is the web preview of a public channel.
		return username(segments[1], raw)

	default:
		return username(segments[0], raw)
	}
}

func username(name, raw string) (ChatRef, error) {
	if !usernamePattern.MatchString(name) {
		return ChatRef{}, fmt.Errorf("%q is not a Telegram username", raw)
	}
	return ChatRef{Kind: RefUsername, Username: name}, nil
}

func invite(hash, raw string) (ChatRef, error) {
	if !invitePattern.MatchString(hash) {
		return ChatRef{}, fmt.Errorf("%q is not an invite link", raw)
	}
	return ChatRef{Kind: RefInvite, Invite: hash}, nil
}

// ResolveChat finds the chat a reference leads to, as the account sees it.
//
// An invite link is only looked at, never used: if the account is already in the chat
// the link names it, and otherwise the answer is a refusal. Joining a chat is something
// the owner does from their own client, not something a page does on the side.
func (u *UserClient) ResolveChat(ctx context.Context, ref ChatRef) (Chat, error) {
	if err := u.Wait(ctx); err != nil {
		return Chat{}, err
	}

	switch ref.Kind {
	case RefID:
		return u.ChatInfo(ctx, ref.ID)

	case RefUsername:
		// A chat the account already knows is not looked up again: Telegram limits
		// username lookups hard, and the dialog list already says who is who.
		if chat, ok := u.cache.byUsername(ref.Username); ok {
			return chat, nil
		}

		resolved, err := u.api().ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: ref.Username})
		if err != nil {
			if tgerr.Is(err, "USERNAME_NOT_OCCUPIED", "USERNAME_INVALID") {
				return Chat{}, fmt.Errorf("nobody on Telegram is called @%s", ref.Username)
			}
			return Chat{}, fmt.Errorf("looking up @%s: %w", ref.Username, err)
		}

		u.cache.addUsers(resolved.Users)
		u.cache.addChats(resolved.Chats)

		id, err := ChatIDOf(resolved.Peer)
		if err != nil {
			return Chat{}, err
		}
		chat, ok := u.cache.chat(id)
		if !ok {
			return Chat{}, fmt.Errorf("@%s resolved to %d, but Telegram did not describe it", ref.Username, id)
		}
		return chat, nil

	case RefInvite:
		answer, err := u.api().MessagesCheckChatInvite(ctx, ref.Invite)
		if err != nil {
			if tgerr.Is(err, "INVITE_HASH_EXPIRED", "INVITE_HASH_INVALID", "INVITE_HASH_EMPTY") {
				return Chat{}, errors.New("this invite link is expired or wrong")
			}
			return Chat{}, fmt.Errorf("looking at the invite link: %w", err)
		}

		already, ok := answer.(*tg.ChatInviteAlready)
		if !ok {
			return Chat{}, errors.New("this account is not a member of the chat behind the invite link, " +
				"and this server does not join chats: join it from Telegram first")
		}

		u.cache.addChats([]tg.ChatClass{already.Chat})
		id, ok := chatIDOfChat(already.Chat)
		if !ok {
			return Chat{}, errors.New("the invite link leads to a chat this account cannot see")
		}
		chat, _ := u.cache.chat(id)
		return chat, nil

	default:
		return Chat{}, errors.New("an unknown kind of chat reference")
	}
}

// chatIDOfChat reads the identifier off a chat as Telegram describes it.
func chatIDOfChat(raw tg.ChatClass) (int64, bool) {
	switch chat := raw.(type) {
	case *tg.Chat:
		return GroupChatID(chat.ID), true
	case *tg.Channel:
		return ChannelChatID(chat.ID), true
	default:
		return 0, false
	}
}
