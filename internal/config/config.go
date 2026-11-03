// Package config turns the environment and command line into a validated
// configuration, and refuses to start on anything ambiguous.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/svesh87/mcp-telegram/internal/cfaccess"
)

// Environment variables. Only secrets live here: the application credentials and the
// bearer. Accounts, bots and their access are kept by the server itself and set on its
// page.
const (
	EnvAPIID     = "TELEGRAM_API_ID"
	EnvAPIHash   = "TELEGRAM_API_HASH"
	EnvAuthToken = "MCP_AUTH_TOKEN"
)

// retiredEnv are variables that configured access before v1. A server that finds one set
// refuses to start: quietly ignoring a list somebody still believes in would be worse than
// stopping, and the bot token among them must not stay in the environment for nothing.
var retiredEnv = []string{
	"TELEGRAM_USER_READ_CHATS",
	"TELEGRAM_USER_WRITE_CHATS",
	"TELEGRAM_BOT_READ_CHATS",
	"TELEGRAM_BOT_WRITE_CHATS",
	"TELEGRAM_BOT_TOKEN",
}

// Config is the validated configuration of one server process.
type Config struct {
	// APIID and APIHash are shared by every account. Zero and empty mean the server runs
	// bots only.
	APIID   int
	APIHash string

	AllowWrite  bool
	Address     string
	AuthToken   string
	SessionDir  string
	DownloadDir string
	// PublicURL is the absolute address the pages are reached at, without a trailing
	// slash.
	PublicURL string
	// Access is the Cloudflare Access check on the pages. Nil means none.
	Access *cfaccess.Config
}

// Flags are the command line values Load needs. Kept separate from parsing so tests
// can build a configuration without touching the global flag set.
type Flags struct {
	AllowWrite       bool
	Address          string
	SessionDir       string
	DownloadDir      string
	PublicURL        string
	AccessTeamDomain string
	AccessAUD        string
	AccessEmail      string
}

// Env reads a variable. Tests substitute a map instead of touching the process
// environment.
type Env func(key string) string

// OSEnv reads the process environment.
func OSEnv(key string) string { return os.Getenv(key) }

// Load validates flags and environment together. Every failure is returned rather
// than logged, so the caller decides how loudly to die.
func Load(flags Flags, env Env) (*Config, error) {
	for _, name := range retiredEnv {
		if env(name) != "" {
			return nil, fmt.Errorf("%s is set, but accounts, bots and chat access are managed on the "+
				"server's page since v1: remove it from the environment, add the bot and mark the chats "+
				"on the page", name)
		}
	}

	cfg := &Config{
		AllowWrite:  flags.AllowWrite,
		Address:     flags.Address,
		SessionDir:  flags.SessionDir,
		DownloadDir: flags.DownloadDir,
		AuthToken:   env(EnvAuthToken),
	}

	var err error
	if cfg.APIID, cfg.APIHash, err = credentials(env, false); err != nil {
		return nil, err
	}

	// The port reaches Telegram with this server's rights, and on loopback any local
	// process can knock. Refusing to start beats serving quietly.
	if cfg.AuthToken == "" {
		return nil, fmt.Errorf("%s is required: refusing to serve without authentication", EnvAuthToken)
	}
	if cfg.Address == "" {
		return nil, errors.New("--address is required")
	}
	if cfg.SessionDir == "" {
		return nil, errors.New("--session-dir is required: the account sessions, the bot tokens and the " +
			"access rules live there, and they have to outlive the container")
	}

	if cfg.PublicURL, err = parsePublicURL(flags.PublicURL); err != nil {
		return nil, err
	}

	if cfg.Access, err = parseAccess(flags); err != nil {
		return nil, err
	}

	return cfg, nil
}

// Credentials reads the application credentials, for the login command, which cannot do
// without them.
func Credentials(env Env) (int, string, error) {
	return credentials(env, true)
}

// credentials reads both or neither: one without the other is a typo, not a choice.
func credentials(env Env, required bool) (int, string, error) {
	raw, hash := env(EnvAPIID), env(EnvAPIHash)

	if raw == "" && hash == "" && !required {
		return 0, "", nil
	}
	if raw == "" || hash == "" {
		return 0, "", fmt.Errorf("accounts need both %s and %s", EnvAPIID, EnvAPIHash)
	}

	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, "", fmt.Errorf("%s must be a number, got %q", EnvAPIID, raw)
	}

	return id, hash, nil
}

// parsePublicURL checks the address the pages build their links from. Behind a proxy that
// strips a path prefix the server cannot work it out for itself, so it is told, and a
// value that would send a browser somewhere odd is refused at startup.
func parsePublicURL(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("--public-url is required: accounts, bots and chat access are managed on " +
			"the server's page, and the page builds its links from this address")
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("--public-url: %w", err)
	}
	if (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "", fmt.Errorf("--public-url must be an absolute http(s) address, got %q", raw)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return "", fmt.Errorf("--public-url must be a plain base address without credentials, query or fragment, got %q", raw)
	}

	return strings.TrimRight(parsed.String(), "/"), nil
}

// parseAccess reads the Cloudflare Access check: all three flags or none. Two out of three
// would look like a lock and open for anyone.
func parseAccess(flags Flags) (*cfaccess.Config, error) {
	team := strings.TrimSpace(flags.AccessTeamDomain)
	aud := strings.TrimSpace(flags.AccessAUD)
	emails := strings.TrimSpace(flags.AccessEmail)

	set := 0
	for _, value := range []string{team, aud, emails} {
		if value != "" {
			set++
		}
	}

	switch set {
	case 0:
		return nil, nil
	case 3:
	default:
		return nil, errors.New("--access-team-domain, --access-aud and --access-email go together: " +
			"give all three to check Cloudflare Access tokens on the pages, or none")
	}

	cfg := &cfaccess.Config{TeamDomain: team, AUD: aud, Emails: cfaccess.ParseEmails(emails)}
	if _, err := cfaccess.New(*cfg); err != nil {
		return nil, fmt.Errorf("Cloudflare Access: %w", err)
	}

	return cfg, nil
}
