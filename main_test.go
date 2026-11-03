package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/cfaccess"
	"github.com/svesh87/mcp-telegram/internal/config"
	"github.com/svesh87/mcp-telegram/internal/telegram"
	"github.com/svesh87/mcp-telegram/internal/transport"
)

func TestVersionFlag(t *testing.T) {
	if err := run([]string{"--version"}); err != nil {
		t.Errorf("--version: %v", err)
	}
}

func TestUnknownFlag(t *testing.T) {
	if err := run([]string{"--what-is-this"}); err == nil {
		t.Error("an unknown flag was accepted")
	}
}

// The flags of v0 are refused with a sentence on what replaced them.
func TestRetiredFlags(t *testing.T) {
	for _, arg := range []string{"--identities=user,bot", "-transport", "--transport=stdio"} {
		err := run([]string{arg})
		if err == nil || !strings.Contains(err.Error(), "since v1") {
			t.Errorf("%s: %v", arg, err)
		}
	}
}

func TestRetiredEnvironmentStopsTheServer(t *testing.T) {
	t.Setenv("MCP_AUTH_TOKEN", "token")
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:abc")

	err := run([]string{"--session-dir", t.TempDir(), "--public-url=https://tg.example.com"})
	if err == nil || !strings.Contains(err.Error(), "TELEGRAM_BOT_TOKEN") || strings.Contains(err.Error(), "123:abc") {
		t.Errorf("a v0 bot token in the environment: %v", err)
	}
}

func TestPublicURLIsRequired(t *testing.T) {
	t.Setenv("MCP_AUTH_TOKEN", "token")

	err := run([]string{"--session-dir", t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "--public-url") {
		t.Errorf("no --public-url: %v", err)
	}
}

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		Address:    "127.0.0.1:0",
		AuthToken:  "token",
		SessionDir: filepath.Join(t.TempDir(), "session"),
		PublicURL:  "https://tg.example.com",
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A fresh server has no accounts and no bots, serves every tool, and its pages work.
func TestSetupOfAFreshServer(t *testing.T) {
	cfg := testConfig(t)
	cfg.DownloadDir = filepath.Join(t.TempDir(), "downloads")
	cfg.AllowWrite = true

	mcpServer, web, err := setup(context.Background(), cfg, quiet())
	if err != nil {
		t.Fatalf("setup: %v", err)
	}

	tools := mcpServer.ListTools()
	for _, name := range []string{"telegram_access_lists", "telegram_user_history", "telegram_bot_send_album", "telegram_user_download"} {
		if _, ok := tools[name]; !ok {
			t.Errorf("%s is not served", name)
		}
	}

	info, err := os.Stat(cfg.SessionDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the session directory is %v (%v)", info, err)
	}
	if _, err := os.Stat(cfg.DownloadDir); err != nil {
		t.Errorf("the download directory was not made: %v", err)
	}

	handler := transport.NewWebHandler(mcpServer, cfg.AuthToken, web)
	request := httptest.NewRequest(http.MethodGet, "/accounts", nil)
	request.Header.Set("Authorization", "Bearer token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Аккаунтов пока нет") {
		t.Errorf("the accounts page answered %d", recorder.Code)
	}
}

func TestSetupWithTheAccessCheck(t *testing.T) {
	cfg := testConfig(t)
	cfg.Access = &cfaccess.Config{TeamDomain: "example.cloudflareaccess.com", AUD: "aud", Emails: []string{"owner@example.com"}}

	_, web, err := setup(context.Background(), cfg, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if web.Verifier == nil {
		t.Error("the Access check was not turned on")
	}

	cfg = testConfig(t)
	cfg.Access = &cfaccess.Config{TeamDomain: "example.cloudflareaccess.com"}
	if _, _, err := setup(context.Background(), cfg, quiet()); err == nil {
		t.Error("an incomplete Access check was accepted")
	}
}

// A v0 session left where it was is pointed at, not silently ignored.
func TestSetupRefusesAV0Session(t *testing.T) {
	cfg := testConfig(t)
	if err := os.MkdirAll(cfg.SessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.SessionDir, telegram.SessionFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := setup(context.Background(), cfg, quiet())
	if err == nil || !strings.Contains(err.Error(), "accounts/old/user.session") {
		t.Errorf("a v0 session: %v", err)
	}
}

func TestSetupRefusesWhatItCannotRead(t *testing.T) {
	write := func(t *testing.T, path, content string) *config.Config {
		t.Helper()
		cfg := testConfig(t)
		full := filepath.Join(cfg.SessionDir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	cases := map[string]*config.Config{
		"a broken access file": write(t, access.FileName, "{"),
		"a broken bot file":    write(t, filepath.Join(telegram.BotsDir, "1.json"), "{"),
		// An account on disk with no credentials to run it with.
		"an account without credentials": write(t, filepath.Join(telegram.AccountsDir, "global", telegram.SessionFile), ""),
	}
	for name, cfg := range cases {
		if _, _, err := setup(context.Background(), cfg, quiet()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// A session directory that cannot be made.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t)
	cfg.SessionDir = filepath.Join(blocked, "file", "session")
	if _, _, err := setup(context.Background(), cfg, quiet()); err == nil {
		t.Error("a session directory under a file was accepted")
	}

	cfg = testConfig(t)
	cfg.DownloadDir = filepath.Join(blocked, "file", "downloads")
	if _, _, err := setup(context.Background(), cfg, quiet()); err == nil {
		t.Error("a download directory under a file was accepted")
	}
}

// The login command refuses before it ever reaches Telegram when something is missing. It
// takes no account name: the account is filed under its Telegram user once signed in.
func TestLoginRefusals(t *testing.T) {
	env := config.Env(func(key string) string {
		return map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "hash"}[key]
	})
	none := config.Env(func(string) string { return "" })
	dir := t.TempDir()

	cases := []struct {
		name string
		args []string
		env  config.Env
		want string
	}{
		{"no session dir", nil, env, "--session-dir"},
		{"no credentials", []string{"--session-dir", dir}, none, "TELEGRAM_API_ID"},
		{"an unknown flag", []string{"--nonsense"}, env, "nonsense"},
		{"the retired account flag", []string{"--account", "global", "--session-dir", dir}, env, "account"},
	}

	for _, c := range cases {
		var out bytes.Buffer
		err := login(c.args, c.env, strings.NewReader(""), &out)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	// Through run, the login command is reached by its name.
	if err := run([]string{"login", "--nonsense"}); err == nil {
		t.Error("the login command took an unknown flag")
	}
}
