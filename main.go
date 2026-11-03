// Command mcp-telegram serves Telegram to an MCP client as any number of user accounts and
// bots, each with its own read and write access to chats.
//
// The access is decided by the owner on the server's own page and kept next to the
// sessions, and a caller holds no Telegram credentials of its own. That is the point of
// the whole thing: reaching a chat means going through this server, and this server
// checks the rules first.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/cfaccess"
	"github.com/svesh87/mcp-telegram/internal/config"
	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/notes"
	"github.com/svesh87/mcp-telegram/internal/telegram"
	"github.com/svesh87/mcp-telegram/internal/tools"
	"github.com/svesh87/mcp-telegram/internal/transport"
)

// version is set at build time. A build without it says so rather than claiming a number.
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "mcp-telegram: "+err.Error())
		os.Exit(1)
	}
}

// retiredFlags were part of v0. Each gets a sentence on what replaced it, rather than the
// flag package's bare "flag provided but not defined".
var retiredFlags = map[string]string{
	"identities": "accounts and bots are added on the server's page since v1; drop --identities",
	"transport":  "the server speaks streamable HTTP only since v1; drop --transport",
}

func run(args []string) error {
	// The login command is separate because it needs a person: the code arrives in
	// Telegram, and nobody but the account owner can type it back.
	if len(args) > 0 && args[0] == "login" {
		return login(args[1:], config.OSEnv, os.Stdin, os.Stdout)
	}

	for _, arg := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if why, ok := retiredFlags[name]; ok && strings.HasPrefix(arg, "-") {
			return errors.New(why)
		}
	}

	flags := flag.NewFlagSet("mcp-telegram", flag.ContinueOnError)
	var (
		allowWrite  = flags.Bool("allow-write", false, "register the writing tools (off by default)")
		address     = flags.String("address", "127.0.0.1:8815", "address to listen on")
		sessionDir  = flags.String("session-dir", "", "directory holding the account sessions, the bot tokens and the access rules")
		downloadDir = flags.String("download-dir", "", "directory for downloaded files; without it the download tools are not offered")
		publicURL   = flags.String("public-url", "",
			"absolute address a browser reaches this server at, e.g. https://tg.example.com; the pages build their links from it")
		accessTeam = flags.String("access-team-domain", "",
			"Cloudflare Access team domain, e.g. example.cloudflareaccess.com; with --access-aud and --access-email, "+
				"every page needs an Access token issued to one of those e-mails")
		accessAUD   = flags.String("access-aud", "", "Cloudflare Access application AUD tag")
		accessEmail = flags.String("access-email", "", "comma-separated e-mail addresses allowed on the pages")
		showVersion = flags.Bool("version", false, "print the version and exit")
	)

	if err := flags.Parse(args); err != nil {
		return err
	}

	if *showVersion {
		fmt.Println("mcp-telegram " + version)
		return nil
	}

	cfg, err := config.Load(config.Flags{
		AllowWrite:       *allowWrite,
		Address:          *address,
		SessionDir:       *sessionDir,
		DownloadDir:      *downloadDir,
		PublicURL:        *publicURL,
		AccessTeamDomain: *accessTeam,
		AccessAUD:        *accessAUD,
		AccessEmail:      *accessEmail,
	}, config.OSEnv)
	if err != nil {
		return err
	}

	// Signals are handled here so that a stop closes the Telegram connections and lets the
	// session files be written out, rather than leaving them as they were mid-flight.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	mcpServer, web, err := setup(ctx, cfg, log)
	if err != nil {
		return err
	}

	served := make(chan error, 1)
	go func() { served <- transport.ServeHTTP(mcpServer, cfg.Address, cfg.AuthToken, web) }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		return nil
	}
}

// setup builds everything the server serves and starts the accounts. It is separate from
// run so that it can be tested without a listening socket.
func setup(ctx context.Context, cfg *config.Config, log *slog.Logger) (*server.MCPServer, *transport.Web, error) {
	// 0700, because the directory holds authorisations for accounts and tokens for bots.
	if err := os.MkdirAll(cfg.SessionDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("session directory %s: %w", cfg.SessionDir, err)
	}

	// A session file where v0 kept it would otherwise sit there unused while the owner
	// wonders why the account is gone.
	if _, err := os.Stat(filepath.Join(cfg.SessionDir, telegram.SessionFile)); err == nil {
		return nil, nil, fmt.Errorf("%s is where v0 kept the session: since v1 every account has a directory "+
			"of its own, move it to %s (for example accounts/old/%s); the server files it under its Telegram "+
			"user once it connects", filepath.Join(cfg.SessionDir, telegram.SessionFile),
			filepath.Join(cfg.SessionDir, telegram.AccountsDir, "<any-name>", telegram.SessionFile), telegram.SessionFile)
	}

	if cfg.DownloadDir != "" {
		if err := os.MkdirAll(cfg.DownloadDir, 0o700); err != nil {
			return nil, nil, fmt.Errorf("download directory %s: %w", cfg.DownloadDir, err)
		}
	}

	rules, err := access.Open(filepath.Join(cfg.SessionDir, access.FileName))
	if err != nil {
		return nil, nil, err
	}

	// The cursors and journals agents keep here live next to the rules.
	feedStore, err := feeds.Open(filepath.Join(cfg.SessionDir, feeds.FileName))
	if err != nil {
		return nil, nil, err
	}
	journal, err := notes.Open(filepath.Join(cfg.SessionDir, notes.Dir))
	if err != nil {
		return nil, nil, err
	}

	bots := telegram.NewBots(telegram.BotsOptions{SessionDir: cfg.SessionDir, Log: log, Context: ctx})
	if err := bots.Load(); err != nil {
		return nil, nil, err
	}

	// Whether a bot has a webhook is not kept on disk: it is the bot owner's to change at
	// any time. It is asked for in the background, so a slow Bot API does not hold up the
	// start, and again whenever the bot's page is opened.
	go func() {
		for _, bot := range bots.List() {
			_, _ = bots.Refresh(ctx, bot.ID)
		}
	}()

	// The accounts connect in the background. One that cannot connect is shown as such on
	// the page and retried; it does not keep the server, or the other accounts, down.
	// An account moves under its Telegram user once it is signed in, and its rules move with
	// it: a new account from its temporary name, and one a person filed under a name of
	// their own, such as a session carried over from v0.
	accounts := telegram.NewAccounts(telegram.AccountsOptions{
		SessionDir: cfg.SessionDir, APIID: cfg.APIID, APIHash: cfg.APIHash, Log: log,
		Renamed: func(from, to string) error {
			if err := rules.Rename(access.AccountOwner(from), access.AccountOwner(to)); err != nil {
				return err
			}
			return feedStore.Rename(from, to)
		},
		// Every dialog list brings the titles and kinds shown with the rules up to date: the
		// identifier alone cannot tell a supergroup from a channel.
		Described: func(chats []telegram.Chat) {
			if err := rules.Describe(transport.Described(chats)); err != nil {
				log.Warn("rule titles not updated", "error", err.Error())
			}
		},
	})
	if err := accounts.Start(ctx); err != nil {
		return nil, nil, err
	}

	var verifier *cfaccess.Verifier
	if cfg.Access != nil {
		if verifier, err = cfaccess.New(*cfg.Access); err != nil {
			return nil, nil, err
		}
	}

	mcpServer := server.NewMCPServer("mcp-telegram", version, server.WithToolCapabilities(true))
	if err := tools.Register(mcpServer, tools.Options{
		Rules:       rules,
		Accounts:    tools.Accounts(accounts),
		Bots:        tools.Bots(bots),
		AllowWrite:  cfg.AllowWrite,
		DownloadDir: cfg.DownloadDir,
		ManageURL:   cfg.PublicURL + "/accounts",
		Feeds:       feedStore,
		Notes:       journal,
	}); err != nil {
		return nil, nil, err
	}

	web := &transport.Web{
		PublicURL: cfg.PublicURL,
		Accounts:  transport.AccountsOf(accounts),
		Bots:      transport.BotsOf(bots),
		Rules:     rules,
		Feeds:     feedStore,
		Notes:     journal,
		Verifier:  verifier,
		Log:       log,
	}

	return mcpServer, web, nil
}

// login signs a new account in from a terminal and files it under its Telegram user, as
// the page does. It is the way in when the code does not arrive through the page. The
// server reads accounts when it starts, so it has to be restarted afterwards.
func login(args []string, env config.Env, in io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("mcp-telegram login", flag.ContinueOnError)
	sessionDir := flags.String("session-dir", "", "the server's session directory")

	if err := flags.Parse(args); err != nil {
		return err
	}

	if *sessionDir == "" {
		return errors.New("--session-dir is required: the server's session directory")
	}

	apiID, apiHash, err := config.Credentials(env)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	_, err = telegram.LoginAccount(ctx, telegram.AccountsOptions{
		SessionDir: *sessionDir, APIID: apiID, APIHash: apiHash,
	}, in, out)
	return err
}
