package telegram

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A token in the shape BotFather gives, made up for these tests.
const goodToken = "777000:AAbbCCddEEffGGhhIIjjKKllMMnnOOpp"

func testBots(t *testing.T, sessionDir string) (*botServer, *Bots) {
	t.Helper()

	fake, client := newBotServer(t)
	fake.answer("getMe", map[string]any{"id": 777000, "is_bot": true, "first_name": "Helper", "username": "helper_bot"})
	fake.answer("getWebhookInfo", map[string]any{"url": ""})

	return fake, NewBots(BotsOptions{SessionDir: sessionDir, BaseURL: client.base, HTTP: client.http})
}

func TestAddBot(t *testing.T) {
	dir := t.TempDir()
	fake, bots := testBots(t, dir)

	bot, err := bots.Add(context.Background(), " "+goodToken+" ")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if bot.ID != 777000 || bot.Handle() != "@helper_bot" || bot.Name != "Helper" || bot.Webhook != "" {
		t.Errorf("the bot is %+v", bot)
	}

	path := filepath.Join(dir, BotsDir, "777000.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the token was not saved: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the token file is %v, want 0600", info.Mode().Perm())
	}

	// The bot is found by its username in any spelling, and by its identifier.
	for _, name := range []string{"@helper_bot", "helper_bot", "@Helper_Bot"} {
		if found, _, ok := bots.ByUsername(name); !ok || found.ID != 777000 {
			t.Errorf("%q did not find the bot", name)
		}
	}
	if _, _, ok := bots.ByID(777000); !ok {
		t.Error("the bot is not found by its identifier")
	}
	if _, _, ok := bots.ByUsername("@other"); ok {
		t.Error("another name found the bot")
	}

	// Another process reads the same bot back.
	again := NewBots(BotsOptions{SessionDir: dir, BaseURL: bots.opts.BaseURL, HTTP: bots.opts.HTTP})
	if err := again.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if list := again.List(); len(list) != 1 || list[0].Username != "helper_bot" || !list[0].AddedAt.Equal(bot.AddedAt) {
		t.Errorf("read back %+v", list)
	}

	// Adding it again replaces the token and keeps when it was first added.
	readded, err := bots.Add(context.Background(), goodToken)
	if err != nil || !readded.AddedAt.Equal(bot.AddedAt) {
		t.Errorf("adding again = (%+v, %v)", readded, err)
	}

	// The token never travels anywhere but the Bot API path.
	for _, path := range fake.paths {
		if !strings.HasPrefix(path, "/bot") {
			t.Errorf("a request went to %s", path)
		}
	}
}

func TestAddBotRefusals(t *testing.T) {
	fake, bots := testBots(t, t.TempDir())

	for _, token := range []string{"", "nonsense", "abc:AAbbCCddEEffGGhhIIjjKKllMMnnOOpp", "777000:short"} {
		_, err := bots.Add(context.Background(), token)
		if err == nil {
			t.Errorf("%q was accepted", token)
			continue
		}
		if token != "" && strings.Contains(err.Error(), token) {
			t.Errorf("the refusal quotes the token: %v", err)
		}
	}

	fake.refuse("getMe", "Unauthorized")
	_, err := bots.Add(context.Background(), goodToken)
	if err == nil || strings.Contains(err.Error(), goodToken) {
		t.Errorf("a revoked token: %v", err)
	}

	// A token whose identifier does not match the bot that answers.
	fake.answer("getMe", map[string]any{"id": 1, "is_bot": true, "username": "other_bot"})
	if _, err := bots.Add(context.Background(), goodToken); err == nil {
		t.Error("a token for another bot was accepted")
	}

	fake.answer("getMe", map[string]any{"id": 777000, "is_bot": false, "username": "person"})
	if _, err := bots.Add(context.Background(), goodToken); err == nil {
		t.Error("a person was taken for a bot")
	}

	if len(bots.List()) != 0 {
		t.Error("a refused bot was kept")
	}
}

func TestAddBotIntoAnUnwritableDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, BotsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, bots := testBots(t, dir)

	if _, err := bots.Add(context.Background(), goodToken); err == nil {
		t.Error("a bot was added with nowhere to keep its token")
	}
	if len(bots.List()) != 0 {
		t.Error("an unsaved bot is in use")
	}
}

// A bot with a webhook belongs to another program. It is shown with the webhook's host,
// never its path, which is often the secret part.
func TestBotWithAWebhook(t *testing.T) {
	fake, bots := testBots(t, t.TempDir())
	fake.answer("getWebhookInfo", map[string]any{"url": "https://hooks.example.com/secret-path"})

	bot, err := bots.Add(context.Background(), goodToken)
	if err != nil {
		t.Fatal(err)
	}
	if bot.Webhook != "https://hooks.example.com" {
		t.Errorf("the webhook is shown as %q", bot.Webhook)
	}

	fake.answer("getWebhookInfo", map[string]any{"url": ""})
	refreshed, err := bots.Refresh(context.Background(), bot.ID)
	if err != nil || refreshed.Webhook != "" {
		t.Errorf("Refresh = (%+v, %v)", refreshed, err)
	}
	if listed := bots.List(); listed[0].Webhook != "" {
		t.Error("the refresh was not kept")
	}

	fake.answer("getWebhookInfo", map[string]any{"url": "::not a url"})
	if refreshed, _ := bots.Refresh(context.Background(), bot.ID); refreshed.Webhook != "set" {
		t.Errorf("an unreadable webhook is shown as %q", refreshed.Webhook)
	}

	if _, err := bots.Refresh(context.Background(), 1); err == nil {
		t.Error("an unknown bot was refreshed")
	}
}

func TestRemoveBot(t *testing.T) {
	dir := t.TempDir()
	_, bots := testBots(t, dir)

	bot, err := bots.Add(context.Background(), goodToken)
	if err != nil {
		t.Fatal(err)
	}

	if err := bots.Remove(bot.ID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, BotsDir, "777000.json")); !os.IsNotExist(err) {
		t.Errorf("the token is still on disk: %v", err)
	}
	if len(bots.List()) != 0 {
		t.Error("the bot is still listed")
	}
	if err := bots.Remove(bot.ID); err == nil {
		t.Error("a bot was removed twice")
	}
}

func TestLoadBotsRefusesBrokenFiles(t *testing.T) {
	write := func(t *testing.T, name string, record any) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, BotsDir), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(record)
		if s, ok := record.(string); ok {
			raw = []byte(s)
		}
		if err := os.WriteFile(filepath.Join(dir, BotsDir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	cases := map[string]string{
		"not json":         write(t, "777000.json", "{"),
		"a token mismatch": write(t, "777000.json", botRecord{ID: 777000, Token: "1:AAbbCCddEEffGGhhIIjjKKllMMnnOOpp"}),
		"a file misnamed":  write(t, "1.json", botRecord{ID: 777000, Token: goodToken}),
	}
	for name, dir := range cases {
		if err := NewBots(BotsOptions{SessionDir: dir}).Load(); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}

	// Files that are not bot files are left alone.
	dir := write(t, ".777000.json-123", "half written")
	if err := os.WriteFile(filepath.Join(dir, BotsDir, "README"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewBots(BotsOptions{SessionDir: dir}).Load(); err != nil {
		t.Errorf("stray files stopped the load: %v", err)
	}

	// Nothing on disk is fine, an unreadable directory is not.
	if err := NewBots(BotsOptions{SessionDir: t.TempDir()}).Load(); err != nil {
		t.Errorf("no bots: %v", err)
	}
	file := t.TempDir()
	if err := os.WriteFile(filepath.Join(file, BotsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewBots(BotsOptions{SessionDir: file}).Load(); err == nil {
		t.Error("an unreadable bots directory was taken for an empty one")
	}
}

func TestWebhookOfABot(t *testing.T) {
	fake, client := newBotServer(t)
	fake.refuse("getWebhookInfo", "Unauthorized")
	if _, err := client.Webhook(context.Background()); err == nil {
		t.Error("a refused webhook query answered")
	}
}
