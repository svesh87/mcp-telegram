package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/cfaccess"
	"github.com/svesh87/mcp-telegram/internal/feeds"
	"github.com/svesh87/mcp-telegram/internal/notes"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// The pages are where the owner decides what this server may do: which accounts it runs,
// which bots, and which chats each of them may read and write. Everything a caller of the
// MCP tools can reach is decided here, so the pages are guarded harder than the tools:
// the same bearer as /mcp, a check that a form was posted from these pages and not from
// another site, and, when configured, a Cloudflare Access token issued to one of the
// owner's e-mail addresses. A service token, which is what agents carry, never gets in.
//
// The page text is in Russian while the rest of this repository is in English, and that
// split is deliberate: the pages are read by one person, the owner, while comments and
// error messages end up in agent transcripts and issues.

// maxForm caps what a form may send. The largest is the dialog list of an account with a
// mode for every chat in it.
const maxForm = 1 << 20

// maxDialogRows caps how many dialogs one page lists; the filter narrows the rest.
const maxDialogRows = 300

// signInWait bounds how long adding an account waits for its connection, before the
// phone number can be sent.
const signInWait = 20 * time.Second

// Account is one account as the pages use it.
type Account interface {
	Account() telegram.Account
	Dialogs(ctx context.Context) ([]telegram.Chat, error)
	RefreshDialogs(ctx context.Context) error
	ResolveChat(ctx context.Context, ref telegram.ChatRef) (telegram.Chat, error)
	Login() LoginService
}

// LoginService is the sign-in as the page sees it: telegram.WebLogin, or a stand-in in
// tests.
type LoginService interface {
	Start(ctx context.Context, phone string) (telegram.LoginStep, error)
	Code(ctx context.Context, flow, code string) (telegram.LoginStep, error)
	Resend(ctx context.Context, flow string) (telegram.LoginStep, error)
	Password(ctx context.Context, flow, password string) (telegram.LoginStep, error)
}

// AccountManager is the server's accounts as the pages use them.
type AccountManager interface {
	Enabled() bool
	Names() []string
	Get(key string) (Account, bool)
	// Add makes a new account, not signed in yet, and answers the key it is filed under
	// until it is.
	Add() (string, Account, error)
	Remove(ctx context.Context, name string) (string, error)
}

// BotChecker is one bot as the pages use it: it can say whether it sees a chat.
type BotChecker interface {
	ResolveChat(ctx context.Context, ref telegram.ChatRef) (telegram.Chat, error)
}

// BotManager is the server's bots as the pages use them.
type BotManager interface {
	List() []telegram.Bot
	ByID(id int64) (telegram.Bot, BotChecker, bool)
	Add(ctx context.Context, token string) (telegram.Bot, error)
	Refresh(ctx context.Context, id int64) (telegram.Bot, error)
	Remove(id int64) error
	// Chats, Discover and Peek put together the list of chats a bot is in, which the Bot
	// API does not give.
	Chats(id int64) (telegram.BotChats, telegram.Discovery)
	Discover(id int64, dialogs []telegram.Chat) error
	Peek(ctx context.Context, id int64) error
}

// Web is everything the pages need. The server always has it: the pages are the only way
// to add an account, a bot or a rule.
type Web struct {
	// PublicURL is the absolute address a browser reaches this server at, without a
	// trailing slash. Every link, form and redirect is built from it, because behind a
	// proxy that strips a path prefix the request alone does not say where the page is.
	PublicURL string
	Accounts  AccountManager
	Bots      BotManager
	Rules     *access.Store
	// Feeds and Notes are shown on the accounts page when set.
	Feeds *feeds.Store
	Notes *notes.Journal
	// Verifier checks the Cloudflare Access token on every page. Nil when the server was
	// started without the --access-* flags.
	Verifier *cfaccess.Verifier
	Log      *slog.Logger
}

func (web *Web) log() *slog.Logger {
	if web.Log == nil {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return web.Log
}

// handler routes the pages and puts the guards in front of them.
func (web *Web) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		web.redirect(w, r, "/accounts")
	})

	mux.HandleFunc("GET /accounts", web.accountsPage)
	mux.HandleFunc("GET /accounts/new", web.newAccountPage)
	mux.HandleFunc("POST /accounts/new", web.addAccount)
	mux.HandleFunc("GET /accounts/{name}", web.accountPage)
	mux.HandleFunc("POST /accounts/{name}/login", web.signIn)
	mux.HandleFunc("POST /accounts/{name}/access", web.saveAccountAccess)
	mux.HandleFunc("POST /accounts/{name}/resolve", web.resolveForAccount)
	mux.HandleFunc("POST /accounts/{name}/refresh", web.refreshDialogs)
	mux.HandleFunc("POST /accounts/{name}/forget", web.forgetAccountRule)
	mux.HandleFunc("GET /accounts/{name}/remove", web.confirmRemoveAccount)
	mux.HandleFunc("POST /accounts/{name}/remove", web.removeAccount)

	mux.HandleFunc("GET /bots/new", web.newBotPage)
	mux.HandleFunc("POST /bots/new", web.addBot)
	mux.HandleFunc("GET /bots/{id}", web.botPage)
	mux.HandleFunc("POST /bots/{id}/access", web.saveBotAccess)
	mux.HandleFunc("POST /bots/{id}/resolve", web.resolveForBot)
	mux.HandleFunc("POST /bots/{id}/discover", web.discoverBotChats)
	mux.HandleFunc("POST /bots/{id}/forget", web.forgetBotRule)

	mux.HandleFunc("GET /feeds/{name}/delete", web.confirmDeleteFeed)
	mux.HandleFunc("POST /feeds/{name}/delete", web.deleteFeed)
	mux.HandleFunc("GET /notes/{name}/clear", web.confirmClearNotes)
	mux.HandleFunc("POST /notes/{name}/clear", web.clearNotes)
	mux.HandleFunc("GET /bots/{id}/remove", web.confirmRemoveBot)
	mux.HandleFunc("POST /bots/{id}/remove", web.removeBot)

	// A form posted from another site would ride on the owner's gateway session. Browsers
	// say where a request came from in Sec-Fetch-Site, and in Origin when they do not; the
	// public address is trusted as well as the Host header, because behind a gateway the
	// two differ.
	crossOrigin := http.NewCrossOriginProtection()
	if err := crossOrigin.AddTrustedOrigin(origin(web.PublicURL)); err != nil {
		panic("transport: public URL " + web.PublicURL + " has no usable origin: " + err.Error())
	}

	var guarded http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		web.headers(w)

		if r.Method == http.MethodPost {
			if err := crossOrigin.Check(r); err != nil {
				http.Error(w, "the form came from another site", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxForm)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "the form could not be read", http.StatusBadRequest)
				return
			}
		}

		mux.ServeHTTP(w, r)
	})

	if web.Verifier != nil {
		guarded = web.Verifier.Require(guarded, func(format string, args ...any) {
			web.log().Warn("page refused", "reason", strings.TrimSpace(fmt.Sprintf(format, args...)))
		})
	}

	return guarded
}

// headers keeps the pages out of caches, frames and other sites' reach.
func (web *Web) headers(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; form-action 'self' "+origin(web.PublicURL)+
			"; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

// redirect sends the browser to a page under the public address, after a POST as a GET.
func (web *Web) redirect(w http.ResponseWriter, r *http.Request, path string) {
	http.Redirect(w, r, web.PublicURL+path, http.StatusSeeOther)
}

// origin is the scheme and host of an address, as a browser sends it in Origin.
func origin(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

// who names the person making a change, for the log. The verified token is trusted over
// the header Access adds next to it, and with no Access in front the header is all there is.
func who(r *http.Request) string {
	if email := cfaccess.Email(r.Context()); email != "" {
		return email
	}
	if email := strings.TrimSpace(r.Header.Get("Cf-Access-Authenticated-User-Email")); email != "" {
		return email
	}
	return "unknown"
}

// audit writes one change to the log: who, whose rule, which chat, from what to what.
// Never a message, never a phone number, never a token.
func (web *Web) audit(r *http.Request, owner access.Owner, chat int64, from, to access.Mode) {
	web.log().Info("access changed",
		"by", who(r), "owner", owner.String(), "chat", chat, "from", from.String(), "to", to.String())
}

func (web *Web) event(r *http.Request, what string, args ...any) {
	web.log().Info(what, append([]any{"by", who(r)}, args...)...)
}

// notices are the fixed messages a redirect can carry. Only a key travels in the address,
// so a link from elsewhere cannot put words on these pages.
var notices = map[string]string{
	"account-removed": "Аккаунт удалён: сессия закрыта, правила доступа стёрты.",
	"bot-removed":     "Бот удалён вместе с токеном и правилами доступа. Токен у BotFather остаётся действующим, отзовите его там, если нужно.",
	"bot-added":       "Бот добавлен. Теперь отметьте чаты, к которым у него есть доступ.",
	"saved":           "Сохранено.",
	"refreshed":       "Список диалогов обновлён.",
	"feed-deleted":    "Фид удалён.",
	"notes-cleared":   "Коллекция очищена.",
	"search-started":  "Поиск чатов бота запущен. Он идёт в фоне; обновите страницу, чтобы увидеть, сколько проверено.",
}

// view is what a page template is given. One shape for every page keeps the templates
// simple; each page fills what it uses.
type view struct {
	Base   string
	Title  string
	Notice string
	Error  string
	Who    string

	AccountsEnabled bool
	Accounts        []accountRow
	Bots            []telegram.Bot

	Name    string
	Account telegram.Account
	Login   loginView
	Filter  string
	Rules   []chatRow
	Dialogs []chatRow
	More    int
	Found   *chatRow

	Bot     telegram.Bot
	Warning string
	// Forget is where the "убрать" buttons of the page post.
	Forget string

	// Feeds and Collections are the agents' cursors and journals, on the accounts page.
	ShowFeeds   bool
	Feeds       []feeds.Feed
	ShowNotes   bool
	Collections []notes.Collection

	// BotChats is the list of chats the bot is known to be in, Search how its search is
	// going, CheckedAt when the account dialogs were last walked for it, and QueueNote why
	// its update queue could not be looked at.
	BotChats  []chatRow
	BotMore   int
	Search    telegram.Discovery
	CheckedAt time.Time
	QueueNote string
}

type accountRow struct {
	Name    string
	Account telegram.Account
}

type chatRow struct {
	ID       int64
	Title    string
	Kind     string
	Username string
	Mode     string
	// Ruled marks a row in a list of dialogs or found chats that already has a rule; such
	// rows come first and stand out.
	Ruled bool
	// Source says where a bot's chat was found.
	Source string
}

type loginView struct {
	Stage    telegram.LoginStage
	Flow     string
	CodeKind string
	NextKind string
	Notice   string
}

func (web *Web) newView(r *http.Request, title string) view {
	v := view{Base: web.PublicURL, Title: title, Who: cfaccess.Email(r.Context())}
	if key := r.URL.Query().Get("done"); key != "" {
		v.Notice = notices[key]
	}
	return v
}

func (web *Web) render(w http.ResponseWriter, status int, name string, v view) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	// A failure here leaves a response already on its way; nothing useful is left to say.
	_ = pages[name].ExecuteTemplate(w, "layout", v)
}

// accountsPage lists the accounts and the bots.
func (web *Web) accountsPage(w http.ResponseWriter, r *http.Request) {
	v := web.newView(r, "Telegram: аккаунты и боты")
	v.AccountsEnabled = web.Accounts.Enabled()

	for _, name := range web.Accounts.Names() {
		if client, ok := web.Accounts.Get(name); ok {
			v.Accounts = append(v.Accounts, accountRow{Name: name, Account: client.Account()})
		}
	}
	v.Bots = web.Bots.List()
	web.progress(&v)

	web.render(w, http.StatusOK, "accounts", v)
}

func (web *Web) newAccountPage(w http.ResponseWriter, r *http.Request) {
	v := web.newView(r, "Новый аккаунт")
	v.AccountsEnabled = web.Accounts.Enabled()
	web.render(w, http.StatusOK, "new-account", v)
}

// addAccount creates the account, waits for its connection and sends the code, so the
// owner goes straight from the number to the code. The account has no name of its own: once
// signed in it is filed under its Telegram user and shown by its @username.
func (web *Web) addAccount(w http.ResponseWriter, r *http.Request) {
	phone := r.PostFormValue("phone")

	v := web.newView(r, "Новый аккаунт")
	v.AccountsEnabled = web.Accounts.Enabled()

	name, client, err := web.Accounts.Add()
	if err != nil {
		v.Error = err.Error()
		web.render(w, http.StatusBadRequest, "new-account", v)
		return
	}
	web.event(r, "account added", "account", name)

	ctx, cancel := context.WithTimeout(r.Context(), signInWait)
	defer cancel()
	for !client.Account().CanSignIn {
		select {
		case <-ctx.Done():
			// The connection is slow; the account page takes it from here.
			web.redirect(w, r, "/accounts/"+name)
			return
		case <-time.After(200 * time.Millisecond):
		}
	}

	step, err := client.Login().Start(r.Context(), phone)
	web.showAccount(w, r, name, client, step, err)
}

// accountFrom finds the account a path names, or answers 404.
func (web *Web) accountFrom(w http.ResponseWriter, r *http.Request) (string, Account, bool) {
	name := r.PathValue("name")
	client, ok := web.Accounts.Get(name)
	if !ok {
		http.Error(w, "there is no such account", http.StatusNotFound)
		return "", nil, false
	}
	return name, client, true
}

func (web *Web) accountPage(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}
	web.showAccount(w, r, name, client, telegram.LoginStep{}, nil)
}

// showAccount renders an account: its sign-in while it is not signed in, its rules and
// dialogs once it is.
func (web *Web) showAccount(w http.ResponseWriter, r *http.Request, name string, client Account,
	step telegram.LoginStep, stepErr error,
) {
	v := web.newView(r, "")
	v.Name = name
	v.Account = client.Account()
	v.Title = "Аккаунт " + v.Account.Handle(name)
	v.Forget = web.PublicURL + "/accounts/" + name + "/forget"
	v.Filter = strings.TrimSpace(r.URL.Query().Get("q"))
	v.Login = loginView{Stage: telegram.StagePhone}
	if stepErr != nil {
		v.Error = stepErr.Error()
	} else if step.Stage != "" {
		v.Login = loginView{Stage: step.Stage, Flow: step.Flow, CodeKind: step.CodeKind, NextKind: step.NextKind,
			Notice: step.Notice}
	}

	owner := access.AccountOwner(name)
	v.Rules = rulesOf(web.Rules, owner)

	if v.Account.State == telegram.StateReady {
		dialogs, err := client.Dialogs(r.Context())
		if err != nil {
			v.Error = err.Error()
		}
		v.Dialogs, v.More = dialogRows(dialogs, web.Rules, owner, v.Filter)
		titled(v.Rules, dialogs)
		web.describe(dialogs)
	}

	web.render(w, http.StatusOK, "account", v)
}

// Described turns chats into what the access rules keep about them for showing.
func Described(chats []telegram.Chat) []access.Chat {
	known := make([]access.Chat, 0, len(chats))
	for _, chat := range chats {
		known = append(known, access.Chat{ID: chat.ID, Title: chat.Title, Kind: chat.Kind})
	}
	return known
}

// describe keeps the titles and kinds stored with the rules current. A failure costs only
// a stale title, so it is logged and the page goes on.
func (web *Web) describe(chats []telegram.Chat) {
	if err := web.Rules.Describe(Described(chats)); err != nil {
		web.log().Warn("rule titles not updated", "error", err.Error())
	}
}

// rulesOf turns an owner's rules into rows: what may be written first, then what may be
// read, each by title, because the chats an agent can write to are the ones to keep an eye
// on.
func rulesOf(rules *access.Store, owner access.Owner) []chatRow {
	var rows []chatRow
	for _, rule := range rules.Rules(owner) {
		kind := rule.Kind
		if kind == "" {
			kind = telegram.ChatKindOf(rule.ID)
		}
		rows = append(rows, chatRow{ID: rule.ID, Title: rule.Title, Kind: kind, Mode: rule.Mode.String()})
	}
	sortRules(rows)
	return rows
}

func sortRules(rows []chatRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Mode != rows[j].Mode {
			return rows[i].Mode == access.Write.String()
		}
		a, b := strings.ToLower(rows[i].Title), strings.ToLower(rows[j].Title)
		if a != b {
			return a < b
		}
		return rows[i].ID < rows[j].ID
	})
}

// titled refreshes the titles of rules from a chat list, which knows the current ones, and
// sorts the rules again by them.
func titled(rows []chatRow, chats []telegram.Chat) {
	known := map[int64]telegram.Chat{}
	for _, chat := range chats {
		known[chat.ID] = chat
	}
	for i := range rows {
		if chat, ok := known[rows[i].ID]; ok {
			rows[i].Title, rows[i].Kind, rows[i].Username = chat.Title, chat.Kind, chat.Username
		}
	}
	sortRules(rows)
}

// dialogRows lists the chats that match the filter: those that already have a rule first,
// marked and with their mode, then the rest in the order given, which for dialogs is
// Telegram's, most recent first. The rest is capped, and the answer says how many more
// there are.
func dialogRows(chats []telegram.Chat, rules *access.Store, owner access.Owner, filter string) ([]chatRow, int) {
	needle := strings.ToLower(filter)
	var ruled, rest []chatRow
	more := 0

	for _, chat := range chats {
		if needle != "" && !strings.Contains(strings.ToLower(chat.Title+" @"+chat.Username+" "+
			strconv.FormatInt(chat.ID, 10)), needle) {
			continue
		}

		row := chatRow{ID: chat.ID, Title: chat.Title, Kind: chat.Kind, Username: chat.Username}
		if mode := rules.Mode(owner, chat.ID); mode != access.None {
			row.Mode, row.Ruled = mode.String(), true
			ruled = append(ruled, row)
			sortRules(ruled)
			continue
		}

		if len(rest) >= maxDialogRows {
			more++
			continue
		}
		row.Mode = access.None.String()
		rest = append(rest, row)
	}

	return append(ruled, rest...), more
}

// stepResend is the form that asks for the code another way; it is not a stage of its own.
const stepResend = "resend"

// signIn hands one sign-in form to the account's sign-in. Which form it was is said by the
// form itself.
func (web *Web) signIn(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}

	login := client.Login()
	flow := r.PostFormValue("flow")

	var step telegram.LoginStep
	var err error
	switch r.PostFormValue("step") {
	case string(telegram.StageCode):
		step, err = login.Code(r.Context(), flow, r.PostFormValue("code"))
	case stepResend:
		step, err = login.Resend(r.Context(), flow)
	case string(telegram.StagePassword):
		step, err = login.Password(r.Context(), flow, r.PostFormValue("password"))
	default:
		step, err = login.Start(r.Context(), r.PostFormValue("phone"))
	}

	if err == nil && step.Stage == telegram.StageDone {
		web.event(r, "account signed in", "account", name)
	}

	web.showAccount(w, r, name, client, step, err)
}

// modeChange is one row of a submitted access form that differs from what is stored.
type modeChange struct {
	chat  int64
	mode  access.Mode
	title string
	kind  string
}

// chatKinds are the kinds a form may say a chat is; anything else is not kept.
var chatKinds = map[string]bool{
	telegram.ChatKindUser: true, telegram.ChatKindGroup: true, telegram.ChatKindChannel: true,
}

// changes reads the access form: a mode-<id> field per row, and a title-<id> beside it
// that is kept for showing only.
//
// A chat with a rule shows twice in one form, among the rules and among the dialogs, so
// its field can come twice. The one the owner changed is the one that differs from what is
// stored; when both do, the later one wins.
func changes(r *http.Request, rules *access.Store, owner access.Owner) ([]modeChange, error) {
	var found []modeChange

	keys := make([]string, 0, len(r.PostForm))
	for key := range r.PostForm {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		raw, ok := strings.CutPrefix(key, "mode-")
		if !ok {
			continue
		}
		chat, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || chat == 0 {
			return nil, errors.New("the form names a chat that is not a number")
		}
		current := rules.Mode(owner, chat)
		mode := current
		for _, value := range r.PostForm[key] {
			parsed, err := access.ParseMode(value)
			if err != nil {
				return nil, err
			}
			if parsed != current {
				mode = parsed
			}
		}
		if mode == current {
			continue
		}

		title := strings.TrimSpace(r.PostFormValue("title-" + raw))
		if len([]rune(title)) > 128 {
			title = string([]rune(title)[:128])
		}
		kind := r.PostFormValue("kind-" + raw)
		if !chatKinds[kind] {
			kind = ""
		}
		found = append(found, modeChange{chat: chat, mode: mode, title: title, kind: kind})
	}

	return found, nil
}

// apply stores the changes and logs each one.
func (web *Web) apply(r *http.Request, owner access.Owner, list []modeChange) error {
	for _, change := range list {
		before, err := web.Rules.Set(owner, change.chat, change.mode, change.title)
		if err != nil {
			return err
		}
		if before != change.mode {
			web.audit(r, owner, change.chat, before, change.mode)
		}
		if change.mode != access.None && change.kind != "" {
			web.describe([]telegram.Chat{{ID: change.chat, Title: change.title, Kind: change.kind}})
		}
	}
	return nil
}

func (web *Web) saveAccountAccess(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}

	owner := access.AccountOwner(name)
	list, err := changes(r, web.Rules, owner)
	if err == nil {
		err = web.apply(r, owner, list)
	}
	if err != nil {
		web.showAccount(w, r, name, client, telegram.LoginStep{}, err)
		return
	}

	web.redirect(w, r, "/accounts/"+name+"?done=saved")
}

// forget takes one chat away from an owner: the "убрать" button on a row with a rule.
func (web *Web) forget(r *http.Request, owner access.Owner) error {
	chat, err := strconv.ParseInt(r.PostFormValue("forget"), 10, 64)
	if err != nil || chat == 0 {
		return errors.New("the form names a chat that is not a number")
	}
	return web.apply(r, owner, []modeChange{{chat: chat, mode: access.None}})
}

func (web *Web) forgetAccountRule(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}
	if err := web.forget(r, access.AccountOwner(name)); err != nil {
		web.showAccount(w, r, name, client, telegram.LoginStep{}, err)
		return
	}
	web.redirect(w, r, "/accounts/"+name+"?done=saved")
}

// refreshDialogs reads the account's dialog list again, so a chat joined since the start
// shows without a restart.
func (web *Web) refreshDialogs(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}
	if err := client.RefreshDialogs(r.Context()); err != nil {
		web.showAccount(w, r, name, client, telegram.LoginStep{}, err)
		return
	}
	web.redirect(w, r, "/accounts/"+name+"?done=refreshed")
}

// resolveForAccount finds the chat behind a link, an @username or an identifier and shows
// it with a form to add it. Nothing is stored until the owner says so.
func (web *Web) resolveForAccount(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}

	ref, err := telegram.ParseChatRef(r.PostFormValue("ref"))
	var chat telegram.Chat
	if err == nil {
		chat, err = client.ResolveChat(r.Context(), ref)
	}

	r.URL.RawQuery = ""
	if err != nil {
		web.showAccount(w, r, name, client, telegram.LoginStep{}, err)
		return
	}

	v := web.foundView(r, "Аккаунт "+client.Account().Handle(name), chat, access.AccountOwner(name))
	v.Forget = web.PublicURL + "/accounts/" + name + "/forget"
	v.Name = name
	v.Account = client.Account()
	v.Rules = rulesOf(web.Rules, access.AccountOwner(name))
	v.Login = loginView{Stage: telegram.StagePhone}
	web.render(w, http.StatusOK, "account", v)
}

func (web *Web) foundView(r *http.Request, title string, chat telegram.Chat, owner access.Owner) view {
	v := web.newView(r, title)
	v.Found = &chatRow{ID: chat.ID, Title: chat.Title, Kind: chat.Kind, Username: chat.Username,
		Mode: web.Rules.Mode(owner, chat.ID).String()}
	return v
}

func (web *Web) confirmRemoveAccount(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}

	v := web.newView(r, "Удалить аккаунт "+client.Account().Handle(name))
	v.Name = name
	v.Account = client.Account()
	v.Rules = rulesOf(web.Rules, access.AccountOwner(name))
	web.render(w, http.StatusOK, "remove-account", v)
}

// confirms says whether what was typed names the account: its key, or how it is shown.
func confirms(typed, key string, account telegram.Account) bool {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		return false
	}
	handle := account.Handle(key)
	return typed == key || strings.EqualFold(typed, handle) ||
		strings.EqualFold("@"+strings.TrimPrefix(typed, "@"), handle)
}

// removeAccount signs the account out, deletes its session and forgets its rules. The
// confirmation page is the only form that posts here, and it says what will happen.
func (web *Web) removeAccount(w http.ResponseWriter, r *http.Request) {
	name, client, ok := web.accountFrom(w, r)
	if !ok {
		return
	}

	v := web.newView(r, "Удалить аккаунт "+client.Account().Handle(name))
	v.Name = name
	v.Account = client.Account()

	if !confirms(r.PostFormValue("confirm"), name, v.Account) {
		v.Error = "Чтобы удалить аккаунт, введите его @username или ID, как в заголовке."
		v.Rules = rulesOf(web.Rules, access.AccountOwner(name))
		web.render(w, http.StatusBadRequest, "remove-account", v)
		return
	}

	warning, err := web.Accounts.Remove(r.Context(), name)
	if err != nil {
		v.Error = err.Error()
		web.render(w, http.StatusInternalServerError, "remove-account", v)
		return
	}
	if err := web.Rules.Forget(access.AccountOwner(name)); err != nil {
		v.Error = err.Error()
		web.render(w, http.StatusInternalServerError, "remove-account", v)
		return
	}
	web.event(r, "account removed", "account", name)

	if warning != "" {
		v = web.newView(r, "Аккаунт удалён")
		v.Notice = notices["account-removed"]
		v.Warning = warning
		v.AccountsEnabled = web.Accounts.Enabled()
		for _, other := range web.Accounts.Names() {
			if c, ok := web.Accounts.Get(other); ok {
				v.Accounts = append(v.Accounts, accountRow{Name: other, Account: c.Account()})
			}
		}
		v.Bots = web.Bots.List()
		web.render(w, http.StatusOK, "accounts", v)
		return
	}

	web.redirect(w, r, "/accounts?done=account-removed")
}

func (web *Web) newBotPage(w http.ResponseWriter, r *http.Request) {
	web.render(w, http.StatusOK, "new-bot", web.newView(r, "Новый бот"))
}

// addBot checks a pasted token with Telegram and keeps it. The token is never put back
// into the page, not even into the form after a refusal.
func (web *Web) addBot(w http.ResponseWriter, r *http.Request) {
	bot, err := web.Bots.Add(r.Context(), r.PostFormValue("token"))
	if err != nil {
		v := web.newView(r, "Новый бот")
		v.Error = err.Error()
		web.render(w, http.StatusBadRequest, "new-bot", v)
		return
	}

	web.event(r, "bot added", "bot", bot.Handle(), "id", bot.ID)
	web.redirect(w, r, "/bots/"+strconv.FormatInt(bot.ID, 10)+"?done=bot-added")
}

// botFrom finds the bot a path names, or answers 404.
func (web *Web) botFrom(w http.ResponseWriter, r *http.Request) (telegram.Bot, BotChecker, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		if bot, checker, ok := web.Bots.ByID(id); ok {
			return bot, checker, true
		}
	}
	http.Error(w, "there is no such bot", http.StatusNotFound)
	return telegram.Bot{}, nil, false
}

// botChatsStale is how old a bot's chat list may get before opening the bot's page looks
// for its chats again.
const botChatsStale = time.Hour

// peekWait bounds the look at the bot's update queue when its page opens.
const peekWait = 5 * time.Second

// botPage shows the chats the bot is known to be in. Opening it adds whatever chats the
// bot's waiting updates name, and starts a search through the accounts' dialogs when the
// last one is missing or old; the search runs in the background and the page says so.
func (web *Web) botPage(w http.ResponseWriter, r *http.Request) {
	bot, _, ok := web.botFrom(w, r)
	if !ok {
		return
	}

	if refreshed, err := web.Bots.Refresh(r.Context(), bot.ID); err == nil {
		bot = refreshed
	}

	var queueNote string
	if bot.Webhook == "" {
		ctx, cancel := context.WithTimeout(r.Context(), peekWait)
		if err := web.Bots.Peek(ctx, bot.ID); err != nil {
			queueNote = "Очередь обновлений бота прочитать не удалось: " + err.Error()
		}
		cancel()
	} else {
		queueNote = "У бота настроен webhook, поэтому его очередь обновлений недоступна; чаты ищутся только через аккаунты."
	}

	chats, search := web.Bots.Chats(bot.ID)
	if !search.Running && (chats.CheckedAt.IsZero() || time.Since(chats.CheckedAt) > botChatsStale) {
		if candidates := web.botCandidates(r.Context()); len(candidates) > 0 {
			if err := web.Bots.Discover(bot.ID, candidates); err == nil {
				web.event(r, "bot chat search started", "bot", bot.Handle(), "dialogs", len(candidates))
			}
		}
	}

	web.showBot(w, r, bot, nil, queueNote)
}

// botCandidates lists the chats to ask the Bot API about, most likely first: the
// accounts' own users, since the owner talks to the bot from them, then the groups and
// channels the accounts are in, then the people they talk to, who may have started the bot.
func (web *Web) botCandidates(ctx context.Context) []telegram.Chat {
	seen := map[int64]bool{}
	var own, groups, people []telegram.Chat

	for _, key := range web.Accounts.Names() {
		client, ok := web.Accounts.Get(key)
		if !ok {
			continue
		}
		account := client.Account()
		if account.State != telegram.StateReady {
			continue
		}
		if account.ID != 0 && !seen[account.ID] {
			seen[account.ID] = true
			own = append(own, telegram.Chat{ID: account.ID, Kind: telegram.ChatKindUser, Title: account.Name,
				Username: account.Username})
		}

		dialogs, err := client.Dialogs(ctx)
		if err != nil {
			continue
		}
		for _, chat := range dialogs {
			if seen[chat.ID] {
				continue
			}
			seen[chat.ID] = true
			if chat.ID < 0 {
				groups = append(groups, chat)
			} else {
				people = append(people, chat)
			}
		}
	}

	return append(append(own, groups...), people...)
}

// showBot renders a bot: the chats it is known to be in and the chats it has rules for,
// one list, the ones with rules first. A bot has no dialog list of its own; the Bot API has
// no such thing, which is what the search is for.
func (web *Web) showBot(w http.ResponseWriter, r *http.Request, bot telegram.Bot, problem error, queueNote string) {
	v := web.newView(r, "Бот "+bot.Handle())
	v.Bot = bot
	v.Forget = web.PublicURL + "/bots/" + strconv.FormatInt(bot.ID, 10) + "/forget"
	v.QueueNote = queueNote
	if problem != nil {
		v.Error = problem.Error()
	}

	owner := access.BotOwner(bot.ID)
	chats, search := web.Bots.Chats(bot.ID)
	v.Search, v.CheckedAt = search, chats.CheckedAt

	known := map[int64]bool{}
	sources := map[int64]string{}
	var list []telegram.Chat
	for _, found := range chats.Chats {
		if !known[found.ID] {
			known[found.ID] = true
			sources[found.ID] = found.Source
			list = append(list, found.Chat)
		}
	}
	// What the search and the queue found is as Telegram describes it now.
	web.describe(list)

	// A chat with a rule shows even when no search found it, so its rule can be changed.
	for _, rule := range rulesOf(web.Rules, owner) {
		if !known[rule.ID] {
			known[rule.ID] = true
			list = append(list, telegram.Chat{ID: rule.ID, Kind: rule.Kind, Title: rule.Title})
		}
	}

	v.BotChats, v.BotMore = dialogRows(list, web.Rules, owner, "")
	for i := range v.BotChats {
		v.BotChats[i].Source = sources[v.BotChats[i].ID]
	}

	web.render(w, http.StatusOK, "bot", v)
}

// discoverBotChats starts a search of the accounts' dialogs for the bot: the "обновить"
// link on its page.
func (web *Web) discoverBotChats(w http.ResponseWriter, r *http.Request) {
	bot, _, ok := web.botFrom(w, r)
	if !ok {
		return
	}

	candidates := web.botCandidates(r.Context())
	if len(candidates) == 0 {
		web.showBot(w, r, bot, errors.New("Нет ни одного аккаунта, вошедшего в Telegram: искать чаты бота негде."), "")
		return
	}
	if err := web.Bots.Discover(bot.ID, candidates); err != nil {
		web.showBot(w, r, bot, err, "")
		return
	}

	web.event(r, "bot chat search started", "bot", bot.Handle(), "dialogs", len(candidates))
	web.redirect(w, r, "/bots/"+strconv.FormatInt(bot.ID, 10)+"?done=search-started")
}

func (web *Web) forgetBotRule(w http.ResponseWriter, r *http.Request) {
	bot, _, ok := web.botFrom(w, r)
	if !ok {
		return
	}
	if err := web.forget(r, access.BotOwner(bot.ID)); err != nil {
		web.showBot(w, r, bot, err, "")
		return
	}
	web.redirect(w, r, "/bots/"+strconv.FormatInt(bot.ID, 10)+"?done=saved")
}

// saveBotAccess stores the bot's rules. A chat is given to a bot only once the bot has
// shown that it sees it: a rule for a chat the bot is not in would look like access and
// work like nothing. Taking a chat away needs no such check.
func (web *Web) saveBotAccess(w http.ResponseWriter, r *http.Request) {
	bot, checker, ok := web.botFrom(w, r)
	if !ok {
		return
	}

	owner := access.BotOwner(bot.ID)
	list, err := changes(r, web.Rules, owner)
	if err != nil {
		web.showBot(w, r, bot, err, "")
		return
	}

	var refused []string
	var accepted []modeChange
	for _, change := range list {
		if change.mode != access.None && web.Rules.Mode(owner, change.chat) == access.None {
			chat, err := checker.ResolveChat(r.Context(), telegram.ChatRef{Kind: telegram.RefID, ID: change.chat})
			if err != nil {
				refused = append(refused, strconv.FormatInt(change.chat, 10)+": "+err.Error())
				continue
			}
			if change.title == "" {
				change.title = chat.Title
			}
			// The Bot API says "supergroup" outright, which the identifier cannot.
			change.kind = chat.Kind
		}
		accepted = append(accepted, change)
	}

	if err := web.apply(r, owner, accepted); err != nil {
		web.showBot(w, r, bot, err, "")
		return
	}

	if len(refused) > 0 {
		r.URL.RawQuery = ""
		web.showBot(w, r, bot, errors.New("Бот не видит эти чаты, они не добавлены: "+strings.Join(refused, "; ")), "")
		return
	}

	web.redirect(w, r, "/bots/"+strconv.FormatInt(bot.ID, 10)+"?done=saved")
}

// resolveForBot finds a chat by link, @username or identifier, through the bot itself:
// getChat answers only for chats the bot is in, which is the check that matters.
func (web *Web) resolveForBot(w http.ResponseWriter, r *http.Request) {
	bot, checker, ok := web.botFrom(w, r)
	if !ok {
		return
	}

	r.URL.RawQuery = ""
	ref, err := telegram.ParseChatRef(r.PostFormValue("ref"))
	var chat telegram.Chat
	if err == nil {
		chat, err = checker.ResolveChat(r.Context(), ref)
	}
	if err != nil {
		web.showBot(w, r, bot, err, "")
		return
	}

	v := web.foundView(r, "Бот "+bot.Handle(), chat, access.BotOwner(bot.ID))
	v.Bot = bot
	v.Forget = web.PublicURL + "/bots/" + strconv.FormatInt(bot.ID, 10) + "/forget"
	web.render(w, http.StatusOK, "bot", v)
}

func (web *Web) confirmRemoveBot(w http.ResponseWriter, r *http.Request) {
	bot, _, ok := web.botFrom(w, r)
	if !ok {
		return
	}

	v := web.newView(r, "Удалить бота "+bot.Handle())
	v.Bot = bot
	v.Rules = rulesOf(web.Rules, access.BotOwner(bot.ID))
	web.render(w, http.StatusOK, "remove-bot", v)
}

func (web *Web) removeBot(w http.ResponseWriter, r *http.Request) {
	bot, _, ok := web.botFrom(w, r)
	if !ok {
		return
	}

	v := web.newView(r, "Удалить бота "+bot.Handle())
	v.Bot = bot

	if strings.TrimPrefix(strings.TrimSpace(r.PostFormValue("confirm")), "@") != bot.Username {
		v.Error = "Чтобы удалить бота, введите его @username."
		v.Rules = rulesOf(web.Rules, access.BotOwner(bot.ID))
		web.render(w, http.StatusBadRequest, "remove-bot", v)
		return
	}

	if err := web.Bots.Remove(bot.ID); err != nil {
		v.Error = err.Error()
		web.render(w, http.StatusInternalServerError, "remove-bot", v)
		return
	}
	if err := web.Rules.Forget(access.BotOwner(bot.ID)); err != nil {
		v.Error = err.Error()
		web.render(w, http.StatusInternalServerError, "remove-bot", v)
		return
	}
	web.event(r, "bot removed", "bot", bot.Handle(), "id", bot.ID)

	web.redirect(w, r, "/accounts?done=bot-removed")
}

// The adapters below fit the server's own sets to what the pages need.

type accountManager struct{ accounts *telegram.Accounts }

// AccountsOf wraps the server's accounts for the pages.
func AccountsOf(accounts *telegram.Accounts) AccountManager { return accountManager{accounts} }

func (m accountManager) Enabled() bool   { return m.accounts.Enabled() }
func (m accountManager) Names() []string { return m.accounts.Names() }

func (m accountManager) Get(name string) (Account, bool) {
	client, ok := m.accounts.Get(name)
	if !ok {
		return nil, false
	}
	return userAccount{client}, true
}

func (m accountManager) Add() (string, Account, error) {
	key, client, err := m.accounts.Add()
	if err != nil {
		return "", nil, err
	}
	return key, userAccount{client}, nil
}

func (m accountManager) Remove(ctx context.Context, name string) (string, error) {
	return m.accounts.Remove(ctx, name)
}

type userAccount struct{ *telegram.UserClient }

func (a userAccount) Login() LoginService { return a.WebLogin() }

type botManager struct{ bots *telegram.Bots }

// BotsOf wraps the server's bots for the pages.
func BotsOf(bots *telegram.Bots) BotManager { return botManager{bots} }

func (m botManager) List() []telegram.Bot { return m.bots.List() }

func (m botManager) Chats(id int64) (telegram.BotChats, telegram.Discovery) { return m.bots.Chats(id) }

func (m botManager) Discover(id int64, dialogs []telegram.Chat) error {
	return m.bots.Discover(id, dialogs)
}

func (m botManager) Peek(ctx context.Context, id int64) error { return m.bots.Peek(ctx, id) }

func (m botManager) ByID(id int64) (telegram.Bot, BotChecker, bool) {
	bot, client, ok := m.bots.ByID(id)
	if !ok {
		return telegram.Bot{}, nil, false
	}
	return bot, client, true
}

func (m botManager) Add(ctx context.Context, token string) (telegram.Bot, error) {
	return m.bots.Add(ctx, token)
}

func (m botManager) Refresh(ctx context.Context, id int64) (telegram.Bot, error) {
	return m.bots.Refresh(ctx, id)
}

func (m botManager) Remove(id int64) error { return m.bots.Remove(id) }
