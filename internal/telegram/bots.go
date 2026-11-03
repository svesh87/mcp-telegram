package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/svesh87/mcp-telegram/internal/access"
)

// BotsDir is where bot tokens live inside the session directory, one file per bot.
const BotsDir = "bots"

// tokenPattern is the shape of a BotFather token: the bot's identifier, a colon, a secret.
var tokenPattern = regexp.MustCompile(`^([0-9]{1,20}):[A-Za-z0-9_-]{20,100}$`)

// Bot is a bot as the page and the tools see it. It never carries the token.
type Bot struct {
	ID       int64     `json:"id"`
	Username string    `json:"username"`
	Name     string    `json:"name,omitempty"`
	AddedAt  time.Time `json:"added_at"`
	// Webhook is where Telegram delivers the bot's updates, scheme and host only, when the
	// bot has a webhook. Such a bot is left alone by the update tool.
	Webhook string `json:"webhook,omitempty"`
}

// Handle is how the bot is addressed: @username.
func (b Bot) Handle() string { return "@" + b.Username }

// botRecord is one token file.
type botRecord struct {
	ID       int64     `json:"id"`
	Username string    `json:"username"`
	Name     string    `json:"name,omitempty"`
	Token    string    `json:"token"`
	AddedAt  time.Time `json:"added_at"`
}

// BotsOptions configures the set of bots.
type BotsOptions struct {
	SessionDir string
	// BaseURL and HTTP stand in for the Bot API in tests.
	BaseURL string
	HTTP    *http.Client
	Log     *slog.Logger
	// Context bounds the background searches for a bot's chats; the server's own.
	Context context.Context
}

// Bots holds every bot this server runs.
//
// A bot is added on the page by pasting the token BotFather gave, and from then on the
// token lives in a file of its own next to the account sessions, readable by this server
// alone. It is never shown again, never logged, and never part of an error: the page knows
// a bot by its @username and its identifier.
type Bots struct {
	dir  string
	opts BotsOptions
	log  *slog.Logger
	now  func() time.Time

	// ctx, interval and after drive the background chat searches; fields so tests need
	// not wait.
	ctx      context.Context
	interval time.Duration
	after    func(time.Duration) <-chan time.Time

	mu   sync.Mutex
	bots map[int64]*runningBot
}

type runningBot struct {
	info   Bot
	client *BotClient
	// chats is the bot's chat list, read from disk on first use.
	chats     *BotChats
	discovery Discovery
}

// NewBots builds the set. Load reads the bots already on disk.
func NewBots(opts BotsOptions) *Bots {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}

	return &Bots{
		dir:      filepath.Join(opts.SessionDir, BotsDir),
		opts:     opts,
		log:      log,
		now:      time.Now,
		ctx:      ctx,
		interval: discoveryInterval,
		after:    time.After,
		bots:     map[int64]*runningBot{},
	}
}

// Load reads every token file. A broken one stops the server: a bot that silently went
// missing would look like a bot whose rights were taken away.
func (b *Bots) Load() error {
	entries, err := os.ReadDir(b.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", b.dir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, chatsSuffix) ||
			strings.HasPrefix(name, ".") {
			continue
		}

		raw, err := os.ReadFile(filepath.Join(b.dir, name))
		if err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}

		var record botRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("%s is not a bot file", name)
		}
		if match := tokenPattern.FindStringSubmatch(record.Token); match == nil ||
			match[1] != strconv.FormatInt(record.ID, 10) || name != strconv.FormatInt(record.ID, 10)+".json" {
			return fmt.Errorf("%s does not hold a token for bot %d", name, record.ID)
		}

		client, err := b.client(record.Token)
		if err != nil {
			return err
		}
		b.bots[record.ID] = &runningBot{
			info:   Bot{ID: record.ID, Username: record.Username, Name: record.Name, AddedAt: record.AddedAt},
			client: client,
		}
	}

	return nil
}

func (b *Bots) client(token string) (*BotClient, error) {
	return NewBot(BotOptions{Token: token, BaseURL: b.opts.BaseURL, HTTP: b.opts.HTTP})
}

// List answers every bot, sorted by username.
func (b *Bots) List() []Bot {
	b.mu.Lock()
	defer b.mu.Unlock()

	list := make([]Bot, 0, len(b.bots))
	for _, running := range b.bots {
		list = append(list, running.info)
	}
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Username) < strings.ToLower(list[j].Username) })
	return list
}

// ByID finds a bot by its identifier.
func (b *Bots) ByID(id int64) (Bot, *BotClient, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	running, ok := b.bots[id]
	if !ok {
		return Bot{}, nil, false
	}
	return running.info, running.client, true
}

// ByUsername finds a bot by @username, with or without the @, in any case.
func (b *Bots) ByUsername(username string) (Bot, *BotClient, bool) {
	wanted := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))

	b.mu.Lock()
	defer b.mu.Unlock()

	for _, running := range b.bots {
		if strings.ToLower(running.info.Username) == wanted {
			return running.info, running.client, true
		}
	}
	return Bot{}, nil, false
}

// Add checks a token with Telegram and keeps it. The same bot added again gets the new
// token, which is how a token revoked at BotFather is replaced.
//
// The token is checked for its shape before it goes anywhere, and no error here ever
// quotes it: a pasted token that turns up in a log is a leaked token.
func (b *Bots) Add(ctx context.Context, token string) (Bot, error) {
	token = strings.TrimSpace(token)
	match := tokenPattern.FindStringSubmatch(token)
	if match == nil {
		return Bot{}, errors.New("this is not a bot token: BotFather gives one that looks like 123456:ABC-DEF…")
	}
	id, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return Bot{}, errors.New("this is not a bot token: the part before the colon is not a number")
	}

	client, err := b.client(token)
	if err != nil {
		return Bot{}, err
	}

	var me botUser
	if err := client.call(ctx, "getMe", nil, &me); err != nil {
		return Bot{}, fmt.Errorf("Telegram did not accept the token: %w", err)
	}
	if !me.IsBot || me.ID != id || me.Username == "" {
		return Bot{}, errors.New("the token does not belong to the bot it names")
	}

	b.mu.Lock()
	added := b.now().UTC()
	if existing, ok := b.bots[id]; ok {
		added = existing.info.AddedAt
	}
	b.mu.Unlock()

	info := Bot{ID: id, Username: me.Username, Name: me.name(), AddedAt: added}
	info.Webhook = b.webhook(ctx, client)

	raw, err := json.MarshalIndent(botRecord{ID: id, Username: me.Username, Name: info.Name, Token: token, AddedAt: added}, "", "  ")
	if err != nil {
		return Bot{}, fmt.Errorf("encoding the bot file: %w", err)
	}

	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return Bot{}, fmt.Errorf("creating %s: %w", b.dir, err)
	}
	if err := access.WriteFileAtomic(filepath.Join(b.dir, strconv.FormatInt(id, 10)+".json"), raw); err != nil {
		return Bot{}, err
	}

	b.mu.Lock()
	b.bots[id] = &runningBot{info: info, client: client}
	b.mu.Unlock()

	b.log.Info("bot added", "bot", info.Handle(), "id", id)
	return info, nil
}

// Refresh asks Telegram again whether the bot has a webhook, for the page to show.
func (b *Bots) Refresh(ctx context.Context, id int64) (Bot, error) {
	info, client, ok := b.ByID(id)
	if !ok {
		return Bot{}, fmt.Errorf("there is no bot %d", id)
	}

	info.Webhook = b.webhook(ctx, client)

	b.mu.Lock()
	if running, ok := b.bots[id]; ok {
		running.info.Webhook = info.Webhook
	}
	b.mu.Unlock()

	return info, nil
}

// webhook answers the scheme and host of the bot's webhook. The path is left out: it is
// often the secret part of a webhook address.
func (b *Bots) webhook(ctx context.Context, client *BotClient) string {
	address, err := client.Webhook(ctx)
	if err != nil || address == "" {
		return ""
	}

	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" {
		return "set"
	}
	return parsed.Scheme + "://" + parsed.Host
}

// Remove forgets a bot and deletes its token file. The token itself stays valid at
// BotFather until it is revoked there.
func (b *Bots) Remove(id int64) error {
	b.mu.Lock()
	running, ok := b.bots[id]
	b.mu.Unlock()
	if !ok {
		return fmt.Errorf("there is no bot %d", id)
	}

	if err := os.Remove(filepath.Join(b.dir, strconv.FormatInt(id, 10)+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("deleting the token of %s: %w", running.info.Handle(), err)
	}
	// The chat list is worth nothing without the bot; a failure to delete it is not one.
	_ = os.Remove(b.chatsPath(id))

	b.mu.Lock()
	delete(b.bots, id)
	b.mu.Unlock()

	b.log.Info("bot removed", "bot", running.info.Handle(), "id", id)
	return nil
}
