package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/svesh87/mcp-telegram/internal/access"
)

// A bot has no list of its chats: the Bot API simply has no such call. The page still
// wants to show the chats a bot is in, so the list is put together from two places, and
// kept in a file next to the bot's token:
//
//   - the dialogs of the server's accounts, each one asked about through the Bot API: is
//     the bot a member of this group or channel, has this person started the bot. That is
//     a request per dialog, so it runs in the background, slowly enough to stay far from
//     Telegram's limits, and the page shows how far it got;
//   - the bot's own update queue, read without confirming anything. Confirming is the MCP
//     tool's business: an update the page confirmed would never reach the tool.

// chatsSuffix ends the name of a bot's chat list file, next to <id>.json.
const chatsSuffix = ".chats.json"

// discoveryInterval spaces the requests of a chat search: twenty a second, well under
// the thirty the Bot API tolerates from one bot.
const discoveryInterval = 50 * time.Millisecond

// retryLimit caps how often one request is retried after Telegram asked to slow down.
const retryLimit = 5

// Where a chat in a bot's list was found.
const (
	FoundMember  = "member"
	FoundPrivate = "private"
	FoundUpdate  = "update"
)

// FoundChat is a chat the bot is known to be in.
type FoundChat struct {
	Chat
	Source string    `json:"source"`
	SeenAt time.Time `json:"seen_at"`
}

// BotChats is a bot's chat list as it was last put together.
type BotChats struct {
	// CheckedAt is when the account dialogs were last walked; zero if never.
	CheckedAt time.Time   `json:"checked_at,omitzero"`
	Chats     []FoundChat `json:"chats"`
}

// Discovery is how a search of the account dialogs is going.
type Discovery struct {
	Running    bool
	Checked    int
	Total      int
	Found      int
	StartedAt  time.Time
	FinishedAt time.Time
	Error      string
}

// ChatMember answers whether a user, the bot itself as a rule, is in a group or channel.
// A restricted member is in it when Telegram says so; a member who left or was banned is
// not.
func (b *BotClient) ChatMember(ctx context.Context, chatID, userID int64) (bool, error) {
	var result struct {
		Status   string `json:"status"`
		IsMember bool   `json:"is_member"`
	}
	if err := b.call(ctx, "getChatMember", map[string]any{"chat_id": chatID, "user_id": userID}, &result); err != nil {
		return false, err
	}

	switch result.Status {
	case "creator", "administrator", "member":
		return true, nil
	case "restricted":
		return result.IsMember, nil
	default:
		return false, nil
	}
}

// chatUpdate is any update that names a chat, for the chat list only.
type chatUpdate struct {
	Message           *botMessage `json:"message"`
	EditedMessage     *botMessage `json:"edited_message"`
	ChannelPost       *botMessage `json:"channel_post"`
	EditedChannelPost *botMessage `json:"edited_channel_post"`
	MyChatMember      *struct {
		Chat          botChat `json:"chat"`
		NewChatMember struct {
			Status string `json:"status"`
		} `json:"new_chat_member"`
	} `json:"my_chat_member"`
	ChatMember *struct {
		Chat botChat `json:"chat"`
	} `json:"chat_member"`
	ChatJoinRequest *struct {
		Chat botChat `json:"chat"`
	} `json:"chat_join_request"`
}

// chat names the chat of an update, and whether the bot is still in it: an update that
// says the bot was removed takes the chat off the list rather than onto it.
func (u chatUpdate) chat() (botChat, bool, bool) {
	for _, message := range []*botMessage{u.Message, u.EditedMessage, u.ChannelPost, u.EditedChannelPost} {
		if message != nil {
			return message.Chat, true, true
		}
	}

	switch {
	case u.MyChatMember != nil:
		status := u.MyChatMember.NewChatMember.Status
		return u.MyChatMember.Chat, status != "left" && status != "kicked", true
	case u.ChatMember != nil:
		return u.ChatMember.Chat, true, true
	case u.ChatJoinRequest != nil:
		return u.ChatJoinRequest.Chat, true, true
	default:
		return botChat{}, false, false
	}
}

// PeekChats reads the chats named in the bot's waiting updates, without confirming any.
//
// getUpdates confirms an update only when called with an offset above it, so this call
// carries no offset at all, and no allowed_updates either, which Telegram would keep as the
// bot's setting. What is waiting stays waiting for the MCP tool.
func (b *BotClient) PeekChats(ctx context.Context) (present, gone []Chat, err error) {
	var updates []chatUpdate
	if err := b.call(ctx, "getUpdates", map[string]any{"limit": 100, "timeout": 0}, &updates); err != nil {
		return nil, nil, err
	}

	for _, update := range updates {
		chat, in, ok := update.chat()
		if !ok || chat.ID == 0 {
			continue
		}
		if in {
			present = append(present, chat.chat())
		} else {
			gone = append(gone, chat.chat())
		}
	}

	return present, gone, nil
}

// beside says whether a chat cannot be one of the bot's own: the bot itself, another bot,
// or one of Telegram's accounts. getChat answers for all of them, so a search that asked
// would take them for people who started the bot.
func beside(chat Chat, botID int64) bool {
	return chat.ID == botID || chat.Bot || chat.Service || (chat.ID > 0 && IsServiceUser(chat.ID))
}

// chatsPath is where a bot's chat list is kept.
func (b *Bots) chatsPath(id int64) string {
	return filepath.Join(b.dir, strconv.FormatInt(id, 10)+chatsSuffix)
}

// loadChats reads a bot's chat list, once. Called with the lock held.
func (b *Bots) loadChats(running *runningBot) {
	if running.chats != nil {
		return
	}

	running.chats = &BotChats{}
	raw, err := os.ReadFile(b.chatsPath(running.info.ID))
	if err != nil {
		return
	}
	// A list that cannot be read is only a list to put together again.
	_ = json.Unmarshal(raw, running.chats)

	// A list written before the bot itself, bots and Telegram's accounts were left out is
	// cleaned of them.
	kept := running.chats.Chats[:0]
	for _, found := range running.chats.Chats {
		if !beside(found.Chat, running.info.ID) {
			kept = append(kept, found)
		}
	}
	if len(kept) != len(running.chats.Chats) {
		running.chats.Chats = kept
		_ = b.saveChats(running.info.ID, running.chats)
	}
}

// saveChats writes a bot's chat list. Called with the lock held.
func (b *Bots) saveChats(id int64, chats *BotChats) error {
	raw, err := json.MarshalIndent(chats, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the chat list: %w", err)
	}
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", b.dir, err)
	}
	return access.WriteFileAtomic(b.chatsPath(id), raw)
}

// Chats answers a bot's chat list and how its search is going.
func (b *Bots) Chats(id int64) (BotChats, Discovery) {
	b.mu.Lock()
	defer b.mu.Unlock()

	running, ok := b.bots[id]
	if !ok {
		return BotChats{}, Discovery{}
	}
	b.loadChats(running)

	chats := *running.chats
	chats.Chats = append([]FoundChat(nil), running.chats.Chats...)
	return chats, running.discovery
}

// Peek adds the chats named in the bot's waiting updates to its list. A bot with a webhook
// has no queue to read.
func (b *Bots) Peek(ctx context.Context, id int64) error {
	info, client, ok := b.ByID(id)
	if !ok {
		return fmt.Errorf("there is no bot %d", id)
	}
	if info.Webhook != "" {
		return errors.New("the bot has a webhook, so its update queue cannot be read")
	}

	present, gone, err := client.PeekChats(ctx)
	if err != nil {
		return err
	}

	kept := present[:0]
	for _, chat := range present {
		if !beside(chat, id) {
			kept = append(kept, chat)
		}
	}
	present = kept

	b.mu.Lock()
	defer b.mu.Unlock()

	running, ok := b.bots[id]
	if !ok {
		return nil
	}
	b.loadChats(running)

	if !merge(running.chats, present, gone, FoundUpdate, b.now().UTC()) {
		return nil
	}
	return b.saveChats(id, running.chats)
}

// merge adds chats to a list and takes others off it, and says whether anything changed.
func merge(list *BotChats, present, gone []Chat, source string, at time.Time) bool {
	changed := false

	drop := map[int64]bool{}
	for _, chat := range gone {
		drop[chat.ID] = true
	}
	kept := list.Chats[:0]
	for _, found := range list.Chats {
		if drop[found.ID] {
			changed = true
			continue
		}
		kept = append(kept, found)
	}
	list.Chats = kept

	index := map[int64]int{}
	for i, found := range list.Chats {
		index[found.ID] = i
	}
	for _, chat := range present {
		if drop[chat.ID] {
			continue
		}
		if i, ok := index[chat.ID]; ok {
			if chat.Title != "" {
				list.Chats[i].Title = chat.Title
			}
			list.Chats[i].SeenAt = at
			continue
		}
		index[chat.ID] = len(list.Chats)
		list.Chats = append(list.Chats, FoundChat{Chat: chat, Source: source, SeenAt: at})
		changed = true
	}

	return changed
}

// Discover walks the given dialogs in the background and asks the Bot API about each one,
// at most twenty requests a second. It returns at once; Chats tells how far it got. A
// search that is already running is not started twice. The bot itself, other bots and
// Telegram's own accounts are not asked about.
func (b *Bots) Discover(id int64, all []Chat) error {
	dialogs := make([]Chat, 0, len(all))
	for _, chat := range all {
		if !beside(chat, id) {
			dialogs = append(dialogs, chat)
		}
	}

	b.mu.Lock()
	running, ok := b.bots[id]
	if !ok {
		b.mu.Unlock()
		return fmt.Errorf("there is no bot %d", id)
	}
	if running.discovery.Running {
		b.mu.Unlock()
		return errors.New("a search for this bot's chats is already running")
	}
	running.discovery = Discovery{Running: true, Total: len(dialogs), StartedAt: b.now().UTC()}
	client := running.client
	b.mu.Unlock()

	go b.discover(id, client, dialogs)
	return nil
}

func (b *Bots) discover(id int64, client *BotClient, dialogs []Chat) {
	ctx := b.ctx
	ticker := time.NewTicker(b.interval)
	defer ticker.Stop()

	var found []Chat
	var failure error

	for _, chat := range dialogs {
		select {
		case <-ctx.Done():
			failure = ctx.Err()
		case <-ticker.C:
		}
		if failure != nil {
			break
		}

		present, err := b.ask(ctx, client, id, chat)
		if err != nil {
			failure = err
			break
		}
		if present {
			found = append(found, chat)
		}

		b.mu.Lock()
		if running, ok := b.bots[id]; ok {
			running.discovery.Checked++
			running.discovery.Found = len(found)
		}
		b.mu.Unlock()
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	running, ok := b.bots[id]
	if !ok {
		return
	}
	running.discovery.Running = false
	running.discovery.FinishedAt = b.now().UTC()

	if failure != nil {
		running.discovery.Error = failure.Error()
		b.log.Warn("bot chat search stopped", "bot", running.info.Handle(), "error", failure.Error())
		return
	}

	// The search replaces what an earlier search found; chats seen in updates stay, as the
	// search cannot see them all (a person who wrote to the bot from another account's
	// view, say).
	b.loadChats(running)
	next := &BotChats{CheckedAt: b.now().UTC()}
	at := next.CheckedAt
	for _, chat := range found {
		source := FoundMember
		if chat.ID > 0 {
			source = FoundPrivate
		}
		next.Chats = append(next.Chats, FoundChat{Chat: chat, Source: source, SeenAt: at})
	}
	seen := map[int64]bool{}
	for _, chat := range found {
		seen[chat.ID] = true
	}
	for _, old := range running.chats.Chats {
		if old.Source == FoundUpdate && !seen[old.ID] {
			next.Chats = append(next.Chats, old)
		}
	}

	running.chats = next
	if err := b.saveChats(id, next); err != nil {
		running.discovery.Error = err.Error()
	}
	b.log.Info("bot chat search finished", "bot", running.info.Handle(), "checked", running.discovery.Checked,
		"found", len(found))
}

// ask finds out whether the bot is in one chat. A person is in the bot's reach when they
// started it, which getChat answers; a group or channel when the bot is a member of it.
// Refusals from Telegram mean "no"; a Bot API that does not answer at all stops the search,
// rather than marking every remaining chat as absent.
func (b *Bots) ask(ctx context.Context, client *BotClient, botID int64, chat Chat) (bool, error) {
	for attempt := 0; ; attempt++ {
		var err error
		present := false
		if chat.ID > 0 {
			_, err = client.ResolveChat(ctx, ChatRef{Kind: RefID, ID: chat.ID})
			present = err == nil
		} else {
			present, err = client.ChatMember(ctx, chat.ID, botID)
		}
		if err == nil {
			return present, nil
		}

		var refusal *BotError
		if !errors.As(err, &refusal) {
			return false, err
		}
		if refusal.Code != 429 {
			return false, nil
		}
		if attempt >= retryLimit {
			return false, errors.New("Telegram keeps asking to slow down: try again later")
		}

		wait := refusal.RetryAfter
		if wait <= 0 {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-b.after(wait):
		}
	}
}
