package transport

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/server"

	"github.com/svesh87/mcp-telegram/internal/access"
	"github.com/svesh87/mcp-telegram/internal/cfaccess"
	"github.com/svesh87/mcp-telegram/internal/telegram"
)

const testPublicURL = "https://tg.example.com/prefix"

const (
	groupChat   = -1001111111111
	channelChat = -1002222222222
	personChat  = 42
)

// fakeLogin stands in for telegram.WebLogin and remembers what reached it.
type fakeLogin struct {
	step telegram.LoginStep
	err  error

	calls []string
	got   []string
}

func (f *fakeLogin) Start(_ context.Context, phone string) (telegram.LoginStep, error) {
	f.calls = append(f.calls, "start")
	f.got = append(f.got, phone)
	return f.step, f.err
}

func (f *fakeLogin) Code(_ context.Context, flow, code string) (telegram.LoginStep, error) {
	f.calls = append(f.calls, "code")
	f.got = append(f.got, flow, code)
	return f.step, f.err
}

func (f *fakeLogin) Resend(_ context.Context, flow string) (telegram.LoginStep, error) {
	f.calls = append(f.calls, "resend")
	f.got = append(f.got, flow)
	return f.step, f.err
}

func (f *fakeLogin) Password(_ context.Context, flow, password string) (telegram.LoginStep, error) {
	f.calls = append(f.calls, "password")
	f.got = append(f.got, flow, password)
	return f.step, f.err
}

type fakeAccount struct {
	state      telegram.Account
	dialogs    []telegram.Chat
	dialogsErr error
	resolved   telegram.Chat
	resolveErr error
	login      *fakeLogin
	refreshed  int
	refreshErr error
}

func (f *fakeAccount) Account() telegram.Account { return f.state }

func (f *fakeAccount) RefreshDialogs(context.Context) error {
	f.refreshed++
	return f.refreshErr
}

func (f *fakeAccount) Dialogs(context.Context) ([]telegram.Chat, error) {
	return f.dialogs, f.dialogsErr
}

func (f *fakeAccount) ResolveChat(_ context.Context, ref telegram.ChatRef) (telegram.Chat, error) {
	if f.resolveErr != nil {
		return telegram.Chat{}, f.resolveErr
	}
	if ref.Kind == telegram.RefID {
		return telegram.Chat{ID: ref.ID, Kind: telegram.ChatKindOf(ref.ID), Title: "by id"}, nil
	}
	return f.resolved, nil
}

func (f *fakeAccount) Login() LoginService { return f.login }

type fakeAccounts struct {
	mu       sync.Mutex
	enabled  bool
	accounts map[string]*fakeAccount
	addErr   error
	warning  string
	removed  []string
}

func (f *fakeAccounts) Enabled() bool { return f.enabled }

func (f *fakeAccounts) Names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := make([]string, 0, len(f.accounts))
	for name := range f.accounts {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (f *fakeAccounts) Get(name string) (Account, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	account, ok := f.accounts[name]
	if !ok {
		return nil, false
	}
	return account, true
}

func (f *fakeAccounts) Add() (string, Account, error) {
	if f.addErr != nil {
		return "", nil, f.addErr
	}
	account := &fakeAccount{
		state: telegram.Account{State: telegram.StateSignIn, CanSignIn: true},
		login: &fakeLogin{step: telegram.LoginStep{Stage: telegram.StageCode, Flow: "flow-1", CodeKind: "in the Telegram app"}},
	}
	f.mu.Lock()
	f.accounts["new-1"] = account
	f.mu.Unlock()
	return "new-1", account, nil
}

func (f *fakeAccounts) Remove(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.accounts[name]; !ok {
		return "", errors.New("no such account")
	}
	delete(f.accounts, name)
	f.removed = append(f.removed, name)
	return f.warning, nil
}

// fakeChecker is a bot that sees only some chats.
type fakeChecker struct{ visible map[int64]telegram.Chat }

func (f *fakeChecker) ResolveChat(_ context.Context, ref telegram.ChatRef) (telegram.Chat, error) {
	if ref.Kind == telegram.RefUsername {
		for _, chat := range f.visible {
			if chat.Username == ref.Username {
				return chat, nil
			}
		}
	}
	if chat, ok := f.visible[ref.ID]; ok && ref.Kind == telegram.RefID {
		return chat, nil
	}
	return telegram.Chat{}, errors.New("Bad Request: chat not found")
}

type fakeBots struct {
	bots    map[int64]telegram.Bot
	checker *fakeChecker
	addErr  error
	added   []string

	chats       telegram.BotChats
	search      telegram.Discovery
	discovered  [][]telegram.Chat
	discoverErr error
	peeked      int
	peekErr     error
}

func (f *fakeBots) Chats(int64) (telegram.BotChats, telegram.Discovery) { return f.chats, f.search }

func (f *fakeBots) Discover(_ int64, dialogs []telegram.Chat) error {
	if f.discoverErr != nil {
		return f.discoverErr
	}
	f.discovered = append(f.discovered, dialogs)
	return nil
}

func (f *fakeBots) Peek(context.Context, int64) error {
	f.peeked++
	return f.peekErr
}

func (f *fakeBots) List() []telegram.Bot {
	var list []telegram.Bot
	for _, bot := range f.bots {
		list = append(list, bot)
	}
	return list
}

func (f *fakeBots) ByID(id int64) (telegram.Bot, BotChecker, bool) {
	bot, ok := f.bots[id]
	return bot, f.checker, ok
}

func (f *fakeBots) Add(_ context.Context, token string) (telegram.Bot, error) {
	f.added = append(f.added, token)
	if f.addErr != nil {
		return telegram.Bot{}, f.addErr
	}
	bot := telegram.Bot{ID: 777, Username: "new_bot"}
	f.bots[bot.ID] = bot
	return bot, nil
}

func (f *fakeBots) Refresh(_ context.Context, id int64) (telegram.Bot, error) {
	bot, ok := f.bots[id]
	if !ok {
		return telegram.Bot{}, errors.New("no such bot")
	}
	return bot, nil
}

func (f *fakeBots) Remove(id int64) error {
	if _, ok := f.bots[id]; !ok {
		return errors.New("no such bot")
	}
	delete(f.bots, id)
	return nil
}

// site is a server with one signed in account, one waiting for its owner, and one bot.
type site struct {
	handler  http.Handler
	web      *Web
	accounts *fakeAccounts
	bots     *fakeBots
	global   *fakeAccount
	waiting  *fakeAccount
	log      *bytes.Buffer
}

func newSite(t *testing.T) *site {
	t.Helper()

	rules, err := access.Open(filepath.Join(t.TempDir(), access.FileName))
	if err != nil {
		t.Fatal(err)
	}

	global := &fakeAccount{
		state: telegram.Account{State: telegram.StateReady, SignedIn: true, Name: "Anna", Username: "anna"},
		dialogs: []telegram.Chat{
			{ID: groupChat, Kind: telegram.ChatKindGroup, Title: "Accounting"},
			{ID: channelChat, Kind: telegram.ChatKindChannel, Title: "News", Username: "news"},
			{ID: personChat, Kind: telegram.ChatKindUser, Title: "Boris"},
		},
		resolved: telegram.Chat{ID: channelChat, Kind: telegram.ChatKindChannel, Title: "News", Username: "news"},
		login:    &fakeLogin{},
	}
	waiting := &fakeAccount{
		state: telegram.Account{State: telegram.StateSignIn, CanSignIn: true},
		login: &fakeLogin{step: telegram.LoginStep{Stage: telegram.StageCode, Flow: "flow-1",
			CodeKind: "in the Telegram app", NextKind: "by SMS"}},
	}

	accounts := &fakeAccounts{enabled: true, accounts: map[string]*fakeAccount{"global": global, "srb": waiting}}
	bots := &fakeBots{
		bots: map[int64]telegram.Bot{555: {ID: 555, Username: "helper_bot", Name: "Helper"}},
		checker: &fakeChecker{visible: map[int64]telegram.Chat{
			groupChat: {ID: groupChat, Kind: telegram.ChatKindGroup, Title: "Accounting"},
		}},
	}

	log := &bytes.Buffer{}
	web := &Web{
		PublicURL: testPublicURL,
		Accounts:  accounts,
		Bots:      bots,
		Rules:     rules,
		Log:       slog.New(slog.NewTextHandler(log, nil)),
	}

	mcpServer := server.NewMCPServer("mcp-telegram", "test", server.WithToolCapabilities(true))
	return &site{
		handler:  NewWebHandler(mcpServer, testToken, web),
		web:      web,
		accounts: accounts,
		bots:     bots,
		global:   global,
		waiting:  waiting,
		log:      log,
	}
}

func withBearer(request *http.Request) *http.Request {
	request.Header.Set("Authorization", "Bearer "+testToken)
	return request
}

func get(path string) *http.Request {
	return withBearer(httptest.NewRequest(http.MethodGet, path, nil))
}

func post(path string, form url.Values) *http.Request {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	return withBearer(request)
}

func (s *site) serve(request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	s.handler.ServeHTTP(recorder, request)
	return recorder
}

func TestPagesNeedTheBearer(t *testing.T) {
	s := newSite(t)

	for _, path := range []string{"/", "/accounts", "/accounts/global", "/bots/555", "/accounts/new"} {
		for _, request := range []*http.Request{
			httptest.NewRequest(http.MethodGet, path, nil),
			httptest.NewRequest(http.MethodGet, path+"?key="+testToken, nil),
		} {
			recorder := s.serve(request)
			if recorder.Code != http.StatusUnauthorized {
				t.Errorf("%s answered %d without the header", request.URL, recorder.Code)
			}
			if strings.Contains(recorder.Body.String(), "<form") {
				t.Errorf("%s showed a form to a stranger", request.URL)
			}
		}
	}
}

func TestRootRedirectsToTheAccounts(t *testing.T) {
	recorder := newSite(t).serve(get("/"))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("/ answered %d", recorder.Code)
	}
	if got := recorder.Header().Get("Location"); got != testPublicURL+"/accounts" {
		t.Errorf("/ redirects to %q", got)
	}
}

// The old sign-in page is gone, and nothing unknown is served.
func TestUnknownPathsAreNotFound(t *testing.T) {
	s := newSite(t)
	for _, path := range []string{"/login", "/accounts/nobody", "/bots/1", "/bots/abc", "/whatever"} {
		if recorder := s.serve(get(path)); recorder.Code != http.StatusNotFound {
			t.Errorf("%s answered %d", path, recorder.Code)
		}
	}
}

func TestPagesKeepThemselvesToThemselves(t *testing.T) {
	recorder := newSite(t).serve(get("/accounts"))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d", recorder.Code)
	}
	for header, want := range map[string]string{
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "form-action 'self' https://tg.example.com;",
	} {
		if got := recorder.Header().Get(header); !strings.Contains(got, want) {
			t.Errorf("%s is %q, want %q in it", header, got, want)
		}
	}
	if strings.Contains(recorder.Body.String(), testToken) {
		t.Error("the bearer token is on the page")
	}
	if strings.Contains(recorder.Body.String(), "<script") {
		t.Error("a page carries a script")
	}
}

func TestTheAccountsPage(t *testing.T) {
	s := newSite(t)
	s.global.state.Problem = "a problem worth showing"
	body := s.serve(get("/accounts")).Body.String()

	for _, want := range []string{
		testPublicURL + "/accounts/global", "Anna", "(@anna)", "работает",
		"ждёт входа", "@helper_bot", testPublicURL + "/bots/555",
		testPublicURL + "/accounts/new", testPublicURL + "/bots/new", "a problem worth showing",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not show %q", want)
		}
	}

	s.accounts.enabled = false
	s.accounts.accounts = map[string]*fakeAccount{}
	s.bots.bots = map[int64]telegram.Bot{}
	body = s.serve(get("/accounts")).Body.String()
	if !strings.Contains(body, "TELEGRAM_API_ID") || strings.Contains(body, "/accounts/new\"") {
		t.Error("a server without credentials offers to add an account")
	}
}

func TestAFormFromAnotherSiteIsRefused(t *testing.T) {
	s := newSite(t)
	form := url.Values{"mode-42": {"write"}}

	request := post("/accounts/global/access", form)
	request.Header.Del("Sec-Fetch-Site")
	request.Header.Set("Origin", "https://evil.example.org")
	if recorder := s.serve(request); recorder.Code != http.StatusForbidden {
		t.Errorf("a cross-site form answered %d", recorder.Code)
	}
	if s.web.Rules.Mode(access.AccountOwner("global"), personChat) != access.None {
		t.Fatal("a cross-site form changed a rule")
	}

	// Behind the gateway the Host header is not the public one; the public origin is trusted.
	request = post("/accounts/global/access", form)
	request.Header.Del("Sec-Fetch-Site")
	request.Header.Set("Origin", "https://tg.example.com")
	if recorder := s.serve(request); recorder.Code != http.StatusSeeOther {
		t.Errorf("a form from the public origin answered %d", recorder.Code)
	}
}

func TestAFormThatCannotBeRead(t *testing.T) {
	s := newSite(t)

	request := post("/accounts/global/access", nil)
	request.Body = http.MaxBytesReader(nil, request.Body, 0)
	request.Body = &errorBody{}
	if recorder := s.serve(request); recorder.Code != http.StatusBadRequest {
		t.Errorf("an unreadable form answered %d", recorder.Code)
	}
}

type errorBody struct{}

func (errorBody) Read([]byte) (int, error) { return 0, errors.New("broken") }
func (errorBody) Close() error             { return nil }

// The account page lists the dialogs, and a saved choice becomes a rule at once, with a
// line in the log that says who changed what.
func TestGivingAnAccountAChat(t *testing.T) {
	s := newSite(t)

	body := s.serve(get("/accounts/global")).Body.String()
	for _, want := range []string{"Accounting", "News", "@news", "Boris", `name="mode--1001111111111"`, "-1001111111111"} {
		if !strings.Contains(body, want) {
			t.Errorf("the account page does not show %q", want)
		}
	}

	request := post("/accounts/global/access", url.Values{
		"mode--1001111111111":  {"write"},
		"title--1001111111111": {"Accounting"},
		"mode-42":              {"none"},
	})
	request.Header.Set("Cf-Access-Authenticated-User-Email", "owner@example.com")
	recorder := s.serve(request)
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != testPublicURL+"/accounts/global?done=saved" {
		t.Fatalf("saving answered %d, %q", recorder.Code, recorder.Header().Get("Location"))
	}

	if s.web.Rules.Mode(access.AccountOwner("global"), groupChat) != access.Write {
		t.Error("the rule was not stored")
	}
	logged := s.log.String()
	for _, want := range []string{"access changed", "by=owner@example.com", `owner="account \"global\""`, "chat=-1001111111111", "from=none", "to=write"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log does not say %q: %s", want, logged)
		}
	}
	if strings.Count(logged, "access changed") != 1 {
		t.Errorf("an unchanged row was logged: %s", logged)
	}

	// The chat now shows among the rules, and on top of the dialogs, marked, with its mode
	// and a button that takes it away.
	body = s.serve(get("/accounts/global?done=saved")).Body.String()
	if !strings.Contains(body, "Сохранено") || strings.Count(body, `name="mode--1001111111111"`) != 2 ||
		!strings.Contains(body, `value="write" selected`) || !strings.Contains(body, `class="ruled"`) ||
		!strings.Contains(body, `formaction="`+testPublicURL+`/accounts/global/forget" name="forget" value="-1001111111111"`) {
		t.Error("the saved rule is not shown as saved")
	}

	// The same chat comes twice in the form; the field that was changed is the one that
	// counts, whichever of the two it is.
	s.serve(post("/accounts/global/access", url.Values{"mode--1001111111111": {"write", "read"}}))
	if s.web.Rules.Mode(access.AccountOwner("global"), groupChat) != access.Read {
		t.Error("a change in the second copy of a row was lost")
	}

	// And it can be taken away again.
	s.serve(post("/accounts/global/access", url.Values{"mode--1001111111111": {"none", "read"}}))
	if s.web.Rules.Mode(access.AccountOwner("global"), groupChat) != access.None {
		t.Error("the rule was not taken away")
	}
}

// "убрать" takes one chat away in one click, and says so in the log.
func TestForgettingOneChat(t *testing.T) {
	s := newSite(t)
	for owner, chat := range map[access.Owner]int64{access.AccountOwner("global"): groupChat, access.BotOwner(555): groupChat} {
		if _, err := s.web.Rules.Set(owner, chat, access.Write, ""); err != nil {
			t.Fatal(err)
		}
	}

	// The rest of the form comes along, and is ignored.
	recorder := s.serve(post("/accounts/global/forget", url.Values{
		"forget": {"-1001111111111"}, "mode-42": {"write"},
	}))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("forgetting answered %d", recorder.Code)
	}
	if s.web.Rules.Mode(access.AccountOwner("global"), groupChat) != access.None ||
		s.web.Rules.Mode(access.AccountOwner("global"), personChat) != access.None {
		t.Error("forgetting did more or less than take one chat away")
	}
	if !strings.Contains(s.log.String(), "to=none") {
		t.Error("forgetting was not logged")
	}

	if recorder := s.serve(post("/bots/555/forget", url.Values{"forget": {"-1001111111111"}})); recorder.Code != http.StatusSeeOther {
		t.Errorf("forgetting a bot's chat answered %d", recorder.Code)
	}
	if s.web.Rules.Mode(access.BotOwner(555), groupChat) != access.None {
		t.Error("the bot's chat was not taken away")
	}

	for _, path := range []string{"/accounts/global/forget", "/bots/555/forget"} {
		body := s.serve(post(path, url.Values{"forget": {"x"}})).Body.String()
		if !strings.Contains(body, "not a number") {
			t.Errorf("%s with nonsense: no explanation", path)
		}
	}
	for _, path := range []string{"/accounts/nobody/forget", "/bots/9/forget"} {
		if recorder := s.serve(post(path, url.Values{"forget": {"1"}})); recorder.Code != http.StatusNotFound {
			t.Errorf("%s answered %d", path, recorder.Code)
		}
	}
}

// What may be written comes first, then what may be read, each by title.
func TestRulesAreOrderedWriteFirst(t *testing.T) {
	s := newSite(t)
	owner := access.AccountOwner("global")
	for chat, rule := range map[int64]struct {
		mode  access.Mode
		title string
	}{1: {access.Read, "Alpha"}, 2: {access.Write, "Zulu"}, 3: {access.Write, "Bravo"}, 4: {access.Read, "Charlie"}} {
		if _, err := s.web.Rules.Set(owner, chat, rule.mode, rule.title); err != nil {
			t.Fatal(err)
		}
	}

	rows := rulesOf(s.web.Rules, owner)
	var got []string
	for _, row := range rows {
		got = append(got, row.Title)
	}
	if strings.Join(got, ",") != "Bravo,Zulu,Alpha,Charlie" {
		t.Errorf("the rules come in the order %v", got)
	}
}

func TestRefreshingTheDialogs(t *testing.T) {
	s := newSite(t)

	recorder := s.serve(post("/accounts/global/refresh", nil))
	if recorder.Code != http.StatusSeeOther || !strings.HasSuffix(recorder.Header().Get("Location"), "?done=refreshed") ||
		s.global.refreshed != 1 {
		t.Errorf("refreshing answered %d, %d refreshes", recorder.Code, s.global.refreshed)
	}

	s.global.refreshErr = errors.New("no connection")
	if body := s.serve(post("/accounts/global/refresh", nil)).Body.String(); !strings.Contains(body, "no connection") {
		t.Error("a failed refresh is not explained")
	}
	if recorder := s.serve(post("/accounts/nobody/refresh", nil)); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown account answered %d", recorder.Code)
	}
}

func TestAccessFormRefusesNonsense(t *testing.T) {
	s := newSite(t)

	for name, form := range map[string]url.Values{
		"not a number": {"mode-abc": {"read"}},
		"chat zero":    {"mode-0": {"read"}},
		"a bad mode":   {"mode-42": {"admin"}},
	} {
		recorder := s.serve(post("/accounts/global/access", form))
		if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `class="box bad"`) {
			t.Errorf("%s: %d", name, recorder.Code)
		}
	}
	if len(s.web.Rules.Rules(access.AccountOwner("global"))) != 0 {
		t.Error("a nonsense form stored a rule")
	}

	if recorder := s.serve(post("/accounts/nobody/access", url.Values{"mode-42": {"read"}})); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown account answered %d", recorder.Code)
	}
}

func TestAnOverlongTitleIsCut(t *testing.T) {
	s := newSite(t)
	s.serve(post("/accounts/global/access", url.Values{
		"mode-42": {"read"}, "title-42": {strings.Repeat("я", 500)},
	}))

	rules := s.web.Rules.Rules(access.AccountOwner("global"))
	if len(rules) != 1 || len([]rune(rules[0].Title)) != 128 {
		t.Errorf("the title was stored as %d characters", len([]rune(rules[0].Title)))
	}
}

func TestTheDialogFilter(t *testing.T) {
	s := newSite(t)

	body := s.serve(get("/accounts/global?q=news")).Body.String()
	if !strings.Contains(body, "News") || strings.Contains(body, "Boris") {
		t.Error("the filter did not filter")
	}
	if !strings.Contains(body, `value="news"`) {
		t.Error("the filter is not kept in its field")
	}

	s.global.dialogsErr = errors.New("dialogs are not there")
	if body := s.serve(get("/accounts/global")).Body.String(); !strings.Contains(body, "dialogs are not there") {
		t.Error("a failed dialog list is not reported")
	}
}

func TestTheDialogListIsCapped(t *testing.T) {
	s := newSite(t)
	s.global.dialogs = nil
	for i := int64(1); i <= maxDialogRows+5; i++ {
		s.global.dialogs = append(s.global.dialogs, telegram.Chat{ID: i, Kind: telegram.ChatKindUser, Title: "person"})
	}

	body := s.serve(get("/accounts/global")).Body.String()
	if strings.Count(body, `<select name="mode-`) != maxDialogRows || !strings.Contains(body, "И ещё 5") {
		t.Error("the dialog list is not capped with a word about the rest")
	}
}

// A link is resolved and shown first; nothing is stored until the owner saves it.
func TestAddingAChatByLink(t *testing.T) {
	s := newSite(t)

	recorder := s.serve(post("/accounts/global/resolve", url.Values{"ref": {"https://t.me/news/55"}}))
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, "Найден чат") || !strings.Contains(body, "-1002222222222") {
		t.Fatalf("the link did not resolve: %d", recorder.Code)
	}
	if len(s.web.Rules.Rules(access.AccountOwner("global"))) != 0 {
		t.Error("resolving stored a rule")
	}

	for _, ref := range []string{"", "https://example.com/x"} {
		body := s.serve(post("/accounts/global/resolve", url.Values{"ref": {ref}})).Body.String()
		if !strings.Contains(body, `class="box bad"`) || strings.Contains(body, "Найден чат") {
			t.Errorf("%q was resolved", ref)
		}
	}

	s.global.resolveErr = errors.New("this account is not a member of the chat")
	body = s.serve(post("/accounts/global/resolve", url.Values{"ref": {"t.me/+AbCdEfGh12345"}})).Body.String()
	if !strings.Contains(body, "not a member") {
		t.Error("a refused invite is not explained")
	}

	if recorder := s.serve(post("/accounts/nobody/resolve", url.Values{"ref": {"1"}})); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown account answered %d", recorder.Code)
	}
}

// An account that is not signed in gets the sign-in instead of the rules.
func TestSigningAnAccountIn(t *testing.T) {
	s := newSite(t)

	body := s.serve(get("/accounts/srb")).Body.String()
	if !strings.Contains(body, `name="phone"`) || !strings.Contains(body, testPublicURL+"/accounts/srb/login") {
		t.Fatal("a waiting account does not offer the phone form")
	}

	steps := []struct {
		form url.Values
		call string
	}{
		{url.Values{"step": {"phone"}, "phone": {"+37400000000"}}, "start"},
		{url.Values{"step": {"code"}, "flow": {"flow-1"}, "code": {"12345"}}, "code"},
		{url.Values{"step": {"resend"}, "flow": {"flow-1"}}, "resend"},
		{url.Values{"step": {"password"}, "flow": {"flow-1"}, "password": {"secret"}}, "password"},
	}
	for _, step := range steps {
		body := s.serve(post("/accounts/srb/login", step.form)).Body.String()
		if strings.Contains(body, "+37400000000") || strings.Contains(body, "secret") {
			t.Errorf("%s: what was typed came back into the page", step.call)
		}
		if !strings.Contains(body, `name="code"`) || !strings.Contains(body, "Прислать код иначе") {
			t.Errorf("%s: the code form is not shown", step.call)
		}
	}

	if got := strings.Join(s.waiting.login.calls, ","); got != "start,code,resend,password" {
		t.Errorf("the sign-in was called %s", got)
	}

	s.waiting.login.step = telegram.LoginStep{Stage: telegram.StagePassword, Flow: "flow-1", Notice: "that password was refused"}
	body = s.serve(post("/accounts/srb/login", url.Values{"step": {"password"}, "flow": {"flow-1"}})).Body.String()
	if !strings.Contains(body, `name="password"`) || !strings.Contains(body, "that password was refused") {
		t.Error("the password form with its notice is not shown")
	}

	s.waiting.login.step = telegram.LoginStep{Stage: telegram.StageDone}
	body = s.serve(post("/accounts/srb/login", url.Values{"step": {"password"}, "flow": {"flow-1"}})).Body.String()
	if !strings.Contains(body, "Вход выполнен") || !strings.Contains(s.log.String(), "account signed in") {
		t.Error("a finished sign-in is not shown or logged")
	}

	s.waiting.login.err = errors.New("the code has expired")
	body = s.serve(post("/accounts/srb/login", url.Values{"step": {"code"}})).Body.String()
	if !strings.Contains(body, "the code has expired") {
		t.Error("a failed step is not explained")
	}

	if recorder := s.serve(post("/accounts/nobody/login", url.Values{})); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown account answered %d", recorder.Code)
	}
}

func TestAddingAnAccount(t *testing.T) {
	s := newSite(t)

	// Only the phone number: the account is named by its Telegram user once signed in.
	body := s.serve(get("/accounts/new")).Body.String()
	if strings.Contains(body, `name="name"`) || !strings.Contains(body, `name="phone"`) {
		t.Fatal("the form is not the phone number alone")
	}

	recorder := s.serve(post("/accounts/new", url.Values{"phone": {"+37400000000"}}))
	body = recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, `name="code"`) ||
		!strings.Contains(body, testPublicURL+"/accounts/new-1/login") {
		t.Fatalf("adding went to %d without the code form", recorder.Code)
	}
	if strings.Contains(body, "+37400000000") {
		t.Error("the phone number came back into the page")
	}
	added := s.accounts.accounts["new-1"]
	if len(added.login.calls) != 1 || added.login.got[0] != "+37400000000" {
		t.Errorf("the code was asked for with %v", added.login.got)
	}
	if !strings.Contains(s.log.String(), "account added") {
		t.Error("adding was not logged")
	}

	s.accounts.addErr = errors.New("cannot run accounts")
	recorder = s.serve(post("/accounts/new", url.Values{"phone": {"1"}}))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "cannot run accounts") {
		t.Errorf("a refused account answered %d", recorder.Code)
	}

	s.accounts.enabled = false
	if body := s.serve(get("/accounts/new")).Body.String(); strings.Contains(body, `name="phone"`) {
		t.Error("a server without credentials offers the form")
	}
}

func TestRemovingAnAccount(t *testing.T) {
	s := newSite(t)
	if _, err := s.web.Rules.Set(access.AccountOwner("global"), groupChat, access.Read, ""); err != nil {
		t.Fatal(err)
	}

	body := s.serve(get("/accounts/global/remove")).Body.String()
	if !strings.Contains(body, `name="confirm"`) || !strings.Contains(body, "(1)") {
		t.Fatal("the confirmation does not say what will go")
	}

	recorder := s.serve(post("/accounts/global/remove", url.Values{"confirm": {"wrong"}}))
	if recorder.Code != http.StatusBadRequest || len(s.accounts.removed) != 0 {
		t.Fatalf("an unconfirmed removal answered %d and removed %v", recorder.Code, s.accounts.removed)
	}

	recorder = s.serve(post("/accounts/global/remove", url.Values{"confirm": {"global"}}))
	if recorder.Code != http.StatusSeeOther || !strings.HasSuffix(recorder.Header().Get("Location"), "/accounts?done=account-removed") {
		t.Fatalf("removing answered %d, %q", recorder.Code, recorder.Header().Get("Location"))
	}
	if len(s.web.Rules.Rules(access.AccountOwner("global"))) != 0 {
		t.Error("the account's rules outlived it")
	}
	if !strings.Contains(s.log.String(), "account removed") {
		t.Error("the removal was not logged")
	}

	if body := s.serve(get("/accounts?done=account-removed")).Body.String(); !strings.Contains(body, "Аккаунт удалён") {
		t.Error("the notice is not shown")
	}

	// A notice key from elsewhere does not put words on the page.
	if body := s.serve(get("/accounts?done=%3Cb%3Ehello%3C%2Fb%3E")).Body.String(); strings.Contains(body, "hello") ||
		strings.Contains(body, `class="box good"`) {
		t.Error("an unknown notice was shown")
	}

	s.accounts.warning = "Telegram did not confirm the sign-out"
	recorder = s.serve(post("/accounts/srb/remove", url.Values{"confirm": {"srb"}}))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "did not confirm") {
		t.Errorf("a removal with a warning answered %d without it", recorder.Code)
	}

	if recorder := s.serve(get("/accounts/nobody/remove")); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown account answered %d", recorder.Code)
	}
	if recorder := s.serve(post("/accounts/nobody/remove", url.Values{"confirm": {"nobody"}})); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown account answered %d", recorder.Code)
	}
}

func TestAddingABot(t *testing.T) {
	s := newSite(t)
	const token = "777:AAbbCCddEEffGGhhIIjjKKllMMnnOOpp"

	if body := s.serve(get("/bots/new")).Body.String(); !strings.Contains(body, `name="token"`) {
		t.Fatal("the form is missing")
	}

	recorder := s.serve(post("/bots/new", url.Values{"token": {token}}))
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != testPublicURL+"/bots/777?done=bot-added" {
		t.Fatalf("adding answered %d, %q", recorder.Code, recorder.Header().Get("Location"))
	}
	if strings.Contains(s.log.String(), token) || !strings.Contains(s.log.String(), "bot added") {
		t.Errorf("the log: %s", s.log.String())
	}

	s.bots.addErr = errors.New("Telegram did not accept the token")
	recorder = s.serve(post("/bots/new", url.Values{"token": {token}}))
	if recorder.Code != http.StatusBadRequest || strings.Contains(recorder.Body.String(), token) {
		t.Error("a refused token came back into the page")
	}
}

// The bot page lists the chats found for the bot, with a switch on each, and the chats it
// has rules for, those first.
func TestTheBotPageListsItsChats(t *testing.T) {
	s := newSite(t)
	s.bots.chats = telegram.BotChats{
		CheckedAt: time.Now(),
		Chats: []telegram.FoundChat{
			{Chat: telegram.Chat{ID: personChat, Kind: telegram.ChatKindUser, Title: "Sergei"}, Source: telegram.FoundPrivate},
			{Chat: telegram.Chat{ID: groupChat, Kind: telegram.ChatKindGroup, Title: "Accounting"}, Source: telegram.FoundMember},
		},
	}
	if _, err := s.web.Rules.Set(access.BotOwner(555), groupChat, access.Write, "Accounting"); err != nil {
		t.Fatal(err)
	}
	// A rule for a chat no search found still shows, so it can be changed.
	if _, err := s.web.Rules.Set(access.BotOwner(555), -1009, access.Read, "Old group"); err != nil {
		t.Fatal(err)
	}

	body := s.serve(get("/bots/555")).Body.String()
	accounting, sergei, old := strings.Index(body, "Accounting"), strings.Index(body, "Sergei"), strings.Index(body, "Old group")
	if accounting < 0 || sergei < 0 || old < 0 || accounting > old || old > sergei {
		t.Errorf("the chats are not in the order write, read, the rest: %d %d %d", accounting, old, sergei)
	}
	for _, want := range []string{"личный чат", "бот в чате", `class="ruled"`, "/bots/555/forget", "Последний поиск"} {
		if !strings.Contains(body, want) {
			t.Errorf("the bot page does not show %q", want)
		}
	}
	// A fresh list starts no search, and the queue was looked at.
	if len(s.bots.discovered) != 0 || s.bots.peeked != 1 {
		t.Errorf("%d searches, %d looks at the queue", len(s.bots.discovered), s.bots.peeked)
	}
}

// With no list yet, or an old one, opening the page starts a search, the accounts' own
// users first: the owner talks to the bot from them.
func TestTheBotPageStartsASearch(t *testing.T) {
	s := newSite(t)
	s.global.state.ID = 9001

	body := s.serve(get("/bots/555")).Body.String()
	if len(s.bots.discovered) != 1 {
		t.Fatalf("%d searches started", len(s.bots.discovered))
	}
	candidates := s.bots.discovered[0]
	if len(candidates) != 4 || candidates[0].ID != 9001 || candidates[1].ID >= 0 || candidates[3].ID != personChat {
		t.Errorf("the search asks about %+v", candidates)
	}
	if strings.Contains(body, "Сохранить") {
		t.Error("a Save button stands over an empty list")
	}

	// A search that is running is shown, and not started again.
	s.bots.search = telegram.Discovery{Running: true, Checked: 3, Total: 10, Found: 1}
	body = s.serve(get("/bots/555")).Body.String()
	if !strings.Contains(body, "проверено 3 из 10") || len(s.bots.discovered) != 1 {
		t.Error("a running search is not shown, or was started twice")
	}

	// An account that is not ready is not asked.
	s.bots.search = telegram.Discovery{}
	s.global.state.State = telegram.StateBroken
	s.serve(get("/bots/555"))
	if len(s.bots.discovered) != 1 {
		t.Error("a search ran with no account to ask")
	}
}

func TestSearchingForTheBotsChats(t *testing.T) {
	s := newSite(t)

	recorder := s.serve(post("/bots/555/discover", nil))
	if recorder.Code != http.StatusSeeOther || !strings.HasSuffix(recorder.Header().Get("Location"), "?done=search-started") {
		t.Fatalf("searching answered %d", recorder.Code)
	}
	if !strings.Contains(s.log.String(), "bot chat search started") {
		t.Error("the search was not logged")
	}

	s.bots.discoverErr = errors.New("a search for this bot's chats is already running")
	if body := s.serve(post("/bots/555/discover", nil)).Body.String(); !strings.Contains(body, "already running") {
		t.Error("a refused search is not explained")
	}

	s.global.state.State = telegram.StateBroken
	if body := s.serve(post("/bots/555/discover", nil)).Body.String(); !strings.Contains(body, "Нет ни одного аккаунта") {
		t.Error("a search with no account is not explained")
	}

	if recorder := s.serve(post("/bots/9/discover", nil)); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown bot answered %d", recorder.Code)
	}
}

func TestTheQueueNotes(t *testing.T) {
	s := newSite(t)
	s.bots.peekErr = errors.New("Conflict: terminated by other getUpdates request")
	if body := s.serve(get("/bots/555")).Body.String(); !strings.Contains(body, "terminated by other") {
		t.Error("a failed look at the queue is not shown")
	}
}

// A bot gets a chat only once Telegram says the bot sees it.
func TestGivingABotAChat(t *testing.T) {
	s := newSite(t)
	owner := access.BotOwner(555)

	recorder := s.serve(post("/bots/555/access", url.Values{
		"mode--1001111111111": {"write"},
		"mode--1002222222222": {"read"},
	}))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "-1002222222222: ") {
		t.Fatalf("a chat the bot does not see was not refused: %d", recorder.Code)
	}
	if s.web.Rules.Mode(owner, groupChat) != access.Write {
		t.Error("the chat the bot sees was not stored")
	}
	if s.web.Rules.Mode(owner, channelChat) != access.None {
		t.Error("a chat the bot does not see was stored")
	}
	if rules := s.web.Rules.Rules(owner); rules[0].Title != "Accounting" {
		t.Errorf("the title from getChat was not kept: %+v", rules)
	}

	// Lowering a mode needs no check.
	recorder = s.serve(post("/bots/555/access", url.Values{"mode--1001111111111": {"read"}}))
	if recorder.Code != http.StatusSeeOther || !strings.HasSuffix(recorder.Header().Get("Location"), "?done=saved") {
		t.Errorf("saving answered %d, %q", recorder.Code, recorder.Header().Get("Location"))
	}

	if recorder := s.serve(post("/bots/555/access", url.Values{"mode-x": {"read"}})); !strings.Contains(recorder.Body.String(), "not a number") {
		t.Error("a broken form is not explained")
	}
	if recorder := s.serve(post("/bots/9/access", url.Values{})); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown bot answered %d", recorder.Code)
	}
}

func TestAddingAChatToABotByLink(t *testing.T) {
	s := newSite(t)
	s.bots.checker.visible[channelChat] = telegram.Chat{ID: channelChat, Kind: telegram.ChatKindChannel, Title: "News", Username: "news"}

	body := s.serve(post("/bots/555/resolve", url.Values{"ref": {"@news"}})).Body.String()
	if !strings.Contains(body, "Найден чат") || !strings.Contains(body, "-1002222222222") {
		t.Error("a public chat was not found through the bot")
	}

	body = s.serve(post("/bots/555/resolve", url.Values{"ref": {"@unknown_chat"}})).Body.String()
	if !strings.Contains(body, "chat not found") {
		t.Error("a chat the bot does not see is not explained")
	}

	if recorder := s.serve(post("/bots/9/resolve", url.Values{"ref": {"1"}})); recorder.Code != http.StatusNotFound {
		t.Errorf("an unknown bot answered %d", recorder.Code)
	}
}

func TestTheBotPageShowsAWebhook(t *testing.T) {
	s := newSite(t)
	s.bots.bots[555] = telegram.Bot{ID: 555, Username: "helper_bot", Webhook: "https://hooks.example.com"}

	body := s.serve(get("/bots/555")).Body.String()
	if !strings.Contains(body, "https://hooks.example.com") || !strings.Contains(body, "другая программа") {
		t.Error("the webhook is not shown")
	}
	if body := s.serve(get("/accounts")).Body.String(); !strings.Contains(body, "https://hooks.example.com") {
		t.Error("the webhook is not on the list")
	}
}

func TestRemovingABot(t *testing.T) {
	s := newSite(t)
	if _, err := s.web.Rules.Set(access.BotOwner(555), groupChat, access.Read, ""); err != nil {
		t.Fatal(err)
	}

	if body := s.serve(get("/bots/555/remove")).Body.String(); !strings.Contains(body, "@helper_bot") {
		t.Fatal("the confirmation does not name the bot")
	}

	if recorder := s.serve(post("/bots/555/remove", url.Values{"confirm": {"other"}})); recorder.Code != http.StatusBadRequest {
		t.Errorf("an unconfirmed removal answered %d", recorder.Code)
	}

	recorder := s.serve(post("/bots/555/remove", url.Values{"confirm": {"@helper_bot"}}))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("removing answered %d", recorder.Code)
	}
	if _, ok := s.bots.bots[555]; ok {
		t.Error("the bot is still there")
	}
	if len(s.web.Rules.Rules(access.BotOwner(555))) != 0 {
		t.Error("the bot's rules outlived it")
	}

	if recorder := s.serve(get("/bots/555/remove")); recorder.Code != http.StatusNotFound {
		t.Errorf("a removed bot answered %d", recorder.Code)
	}
	if recorder := s.serve(post("/bots/555/remove", url.Values{"confirm": {"@helper_bot"}})); recorder.Code != http.StatusNotFound {
		t.Errorf("a removed bot answered %d", recorder.Code)
	}
}

// With the Access flags every page needs a token for a person; /mcp and /healthz stay as
// they were, because agents reach /mcp with a service token by design.
func TestCloudflareAccessGuardsThePages(t *testing.T) {
	s := newSite(t)
	verifier, err := cfaccess.New(cfaccess.Config{TeamDomain: "example.cloudflareaccess.com", AUD: "aud",
		Emails: []string{"owner@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	s.web.Verifier = verifier
	mcpServer := server.NewMCPServer("mcp-telegram", "test", server.WithToolCapabilities(true))
	s.handler = NewWebHandler(mcpServer, testToken, s.web)

	for _, path := range []string{"/", "/accounts", "/accounts/global", "/bots/555"} {
		if recorder := s.serve(get(path)); recorder.Code != http.StatusForbidden {
			t.Errorf("%s without an Access token answered %d", path, recorder.Code)
		}
	}

	if recorder := s.serve(httptest.NewRequest(http.MethodGet, HealthPath, nil)); recorder.Code != http.StatusOK {
		t.Errorf("health answered %d", recorder.Code)
	}

	request := withBearer(httptest.NewRequest(http.MethodPost, MCPPath, initializeBody()))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if recorder := s.serve(request); recorder.Code != http.StatusOK {
		t.Errorf("/mcp answered %d behind the Access check", recorder.Code)
	}
}

func TestWhoMadeAChange(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	if who(request) != "unknown" {
		t.Error("an anonymous change has a name")
	}
}

func TestOrigin(t *testing.T) {
	if got := origin("https://tg.example.com:8443/prefix"); got != "https://tg.example.com:8443" {
		t.Errorf("origin = %q", got)
	}
	if got := origin("://"); got != "" {
		t.Errorf("origin of nonsense = %q", got)
	}
}

func TestStateAndKindWords(t *testing.T) {
	state := funcs["state"].(func(telegram.ConnState) string)
	for _, s := range []telegram.ConnState{telegram.StateLoading, telegram.StateBroken, telegram.StateStopped, telegram.StateConnecting} {
		if state(s) == "" {
			t.Errorf("%s has no word", s)
		}
	}
	kind := funcs["kind"].(func(string) string)
	if kind("something") != "something" || kind(telegram.ChatKindChannel) != "канал" {
		t.Error("kinds are not named")
	}
}

func TestAWebWithoutALogStillWorks(t *testing.T) {
	s := newSite(t)
	s.web.Log = nil
	s.serve(post("/accounts/global/access", url.Values{"mode-42": {"read"}}))
	if s.web.Rules.Mode(access.AccountOwner("global"), personChat) != access.Read {
		t.Error("a change without a log was lost")
	}
}

func TestTheAdaptersReachTheRealSets(t *testing.T) {
	dir := t.TempDir()
	accounts := AccountsOf(telegram.NewAccounts(telegram.AccountsOptions{SessionDir: dir}))
	if accounts.Enabled() || len(accounts.Names()) != 0 {
		t.Error("an empty set without credentials is enabled or has accounts")
	}
	if _, ok := accounts.Get("x"); ok {
		t.Error("an empty set found an account")
	}
	if _, _, err := accounts.Add(); err == nil {
		t.Error("an account was added without credentials")
	}
	if _, err := accounts.Remove(context.Background(), "x"); err == nil {
		t.Error("a missing account was removed")
	}

	bots := BotsOf(telegram.NewBots(telegram.BotsOptions{SessionDir: dir}))
	if len(bots.List()) != 0 {
		t.Error("an empty set has bots")
	}
	if _, _, ok := bots.ByID(1); ok {
		t.Error("an empty set found a bot")
	}
	if _, err := bots.Add(context.Background(), "nonsense"); err == nil {
		t.Error("nonsense was added as a bot")
	}
	if _, err := bots.Refresh(context.Background(), 1); err == nil {
		t.Error("a missing bot was refreshed")
	}
	if err := bots.Remove(1); err == nil {
		t.Error("a missing bot was removed")
	}
	if chats, search := bots.Chats(1); len(chats.Chats) != 0 || search.Running {
		t.Error("a missing bot has chats")
	}
	if err := bots.Discover(1, nil); err == nil {
		t.Error("a missing bot was searched")
	}
	if err := bots.Peek(context.Background(), 1); err == nil {
		t.Error("a missing bot's queue was read")
	}
}

// A supergroup is a group, which its -100 identifier alone does not say. The kind comes
// from Telegram: with the row of the form, from getChat for a bot, and from the dialog list
// whenever a page shows it.
func TestASupergroupIsAGroup(t *testing.T) {
	s := newSite(t)
	owner := access.AccountOwner("global")

	s.serve(post("/accounts/global/access", url.Values{
		"mode--1001111111111": {"read"}, "title--1001111111111": {"Accounting"}, "kind--1001111111111": {"group"},
		"mode--1002222222222": {"read"}, "kind--1002222222222": {"admin"},
	}))
	kinds := map[int64]string{}
	for _, row := range rulesOf(s.web.Rules, owner) {
		kinds[row.ID] = row.Kind
	}
	if kinds[groupChat] != telegram.ChatKindGroup {
		t.Errorf("the supergroup is kept as %q", kinds[groupChat])
	}
	// A kind that is not one is not kept; the identifier's guess stands in.
	if kinds[channelChat] != telegram.ChatKindChannel {
		t.Errorf("a nonsense kind gave %q", kinds[channelChat])
	}

	// A rule saved with the identifier's guess is corrected once the dialogs are shown.
	if _, err := s.web.Rules.Set(owner, -1003333333333, access.Read, "Чат"); err != nil {
		t.Fatal(err)
	}
	s.global.dialogs = append(s.global.dialogs, telegram.Chat{ID: -1003333333333, Kind: telegram.ChatKindGroup, Title: "Сербские IT Предузетники"})
	s.serve(get("/accounts/global"))
	for _, rule := range s.web.Rules.Rules(owner) {
		if rule.ID == -1003333333333 && (rule.Kind != telegram.ChatKindGroup || rule.Title != "Сербские IT Предузетники") {
			t.Errorf("the stored rule is %+v", rule)
		}
	}

	// A bot's chat takes the kind getChat gives.
	s.bots.checker.visible[groupChat] = telegram.Chat{ID: groupChat, Kind: telegram.ChatKindGroup, Title: "Accounting"}
	s.serve(post("/bots/555/access", url.Values{"mode--1001111111111": {"read"}}))
	if rules := s.web.Rules.Rules(access.BotOwner(555)); len(rules) != 1 || rules[0].Kind != telegram.ChatKindGroup {
		t.Errorf("the bot's rule is %+v", rules)
	}
}

func TestConfirmingARemoval(t *testing.T) {
	account := telegram.Account{ID: 5, Username: "anna"}
	for _, typed := range []string{"5", "@anna", "anna", " @Anna "} {
		if !confirms(typed, "5", account) {
			t.Errorf("%q did not confirm", typed)
		}
	}
	for _, typed := range []string{"", "6", "@boris"} {
		if confirms(typed, "5", account) {
			t.Errorf("%q confirmed", typed)
		}
	}
}
