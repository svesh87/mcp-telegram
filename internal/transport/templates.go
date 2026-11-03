package transport

import (
	"html/template"
	"strings"

	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// The pages are a handful of templates with nothing external: the server is built FROM
// scratch and a page must not depend on anything it cannot serve itself. There is no
// script on any of them; every change is a plain form.

var funcs = template.FuncMap{
	"state": func(state telegram.ConnState) string {
		switch state {
		case telegram.StateReady:
			return "работает"
		case telegram.StateLoading:
			return "загружает чаты"
		case telegram.StateSignIn:
			return "ждёт входа"
		case telegram.StateBroken:
			return "нет связи"
		case telegram.StateStopped:
			return "остановлен"
		default:
			return "подключается"
		}
	},
	"kind": func(kind string) string {
		switch kind {
		case telegram.ChatKindUser:
			return "человек"
		case telegram.ChatKindGroup:
			return "группа"
		case telegram.ChatKindChannel:
			return "канал"
		default:
			return kind
		}
	},
	"source": func(source string) string {
		switch source {
		case telegram.FoundMember:
			return "бот в чате"
		case telegram.FoundPrivate:
			return "личный чат"
		case telegram.FoundUpdate:
			return "из обновлений"
		default:
			return ""
		}
	},
}

const layout = `
{{ define "layout" -}}
<!doctype html>
<html lang="ru">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>{{ .Title }}</title>
<style>
:root { color-scheme: light dark; }
body {
  font: 16px/1.5 system-ui, sans-serif;
  max-width: 52rem; margin: 2rem auto; padding: 0 1rem;
}
h1 { font-size: 1.3rem; margin-bottom: .3rem; }
h2 { font-size: 1.1rem; margin-top: 2rem; }
nav { display: flex; gap: 1rem; color: GrayText; }
p.lead, .muted { color: GrayText; }
form.stack { display: grid; gap: .8rem; margin: 1rem 0; max-width: 34rem; }
form.inline { display: flex; gap: .5rem; flex-wrap: wrap; align-items: end; margin: 1rem 0; }
label { display: grid; gap: .3rem; }
input, select {
  font: inherit; padding: .4rem .6rem;
  border: 1px solid GrayText; border-radius: .4rem; background: Field; color: FieldText;
}
button {
  font: inherit; padding: .5rem 1rem; border: 0; border-radius: .4rem;
  background: Highlight; color: HighlightText; cursor: pointer;
}
button.danger { background: #c0392b; color: white; }
button.link { background: none; color: LinkText; padding: 0; text-decoration: underline; }
table { border-collapse: collapse; width: 100%; }
th, td { text-align: left; padding: .35rem .5rem; border-bottom: 1px solid color-mix(in srgb, GrayText 40%, transparent); vertical-align: top; }
tr.ruled td { background: color-mix(in srgb, Highlight 12%, transparent); }
td.id { font-family: ui-monospace, monospace; font-size: .9em; }
.box { border: 1px solid GrayText; border-radius: .5rem; padding: .8rem 1rem; margin: 1rem 0; }
.bad { border-color: #c0392b; }
.good { border-color: #2e7d32; }
</style>
</head>
<body>
<nav><a href="{{ .Base }}/accounts">Аккаунты и боты</a>{{ if .Who }}<span>{{ .Who }}</span>{{ end }}</nav>
<h1>{{ .Title }}</h1>
{{ if .Notice }}<div class="box good">{{ .Notice }}</div>{{ end }}
{{ if .Warning }}<div class="box bad">{{ .Warning }}</div>{{ end }}
{{ if .Error }}<div class="box bad">{{ .Error }}</div>{{ end }}
{{ template "content" . }}
</body>
</html>
{{- end }}

{{ define "who" -}}
{{ if .Name }}{{ .Name }}{{ end }}{{ if .Username }} (@{{ .Username }}){{ end }}
{{- end }}

{{ define "mode" -}}
<select name="mode-{{ .ID }}" aria-label="доступ к {{ .ID }}">
  <option value="none"{{ if eq .Mode "none" }} selected{{ end }}>нет</option>
  <option value="read"{{ if eq .Mode "read" }} selected{{ end }}>чтение</option>
  <option value="write"{{ if eq .Mode "write" }} selected{{ end }}>запись</option>
</select>
<input type="hidden" name="title-{{ .ID }}" value="{{ .Title }}">
<input type="hidden" name="kind-{{ .ID }}" value="{{ .Kind }}">
{{- end }}

{{ define "chat" -}}
<td>{{ if .Title }}{{ .Title }}{{ else }}<span class="muted">без названия</span>{{ end }}{{ if .Username }} <span class="muted">@{{ .Username }}</span>{{ end }}{{ if .Source }}<br><span class="muted">{{ source .Source }}</span>{{ end }}</td>
<td>{{ kind .Kind }}</td>
<td class="id">{{ .ID }}</td>
{{- end }}

{{/* rows lists chats with a mode switch each, and an "убрать" button on the ones with a
     rule. The button posts the same form to the forget address; only its own value is read
     there. */}}
{{ define "rows" -}}
<table>
<tr><th>Чат</th><th>Тип</th><th>ID</th><th>Доступ</th><th></th></tr>
{{ range .Rows }}<tr{{ if .Ruled }} class="ruled"{{ end }}>{{ template "chat" . }}<td>{{ template "mode" . }}</td>
<td>{{ if ne .Mode "none" }}<button type="submit" class="link" formaction="{{ $.Forget }}" name="forget" value="{{ .ID }}">убрать</button>{{ end }}</td></tr>
{{ end }}
</table>
{{- end }}
`

const accountsPage = `
{{ define "content" }}
<p class="lead">
  Здесь решается, что может этот сервер: от имени каких аккаунтов и ботов он ходит в
  Telegram и какие чаты каждому из них можно читать и в какие писать. Инструменты MCP
  этого изменить не могут.
</p>

<h2>Аккаунты</h2>
{{ if .Accounts }}
<table>
<tr><th>Аккаунт</th><th>Кто вошёл</th><th>Состояние</th></tr>
{{ range .Accounts }}<tr>
  <td><a href="{{ $.Base }}/accounts/{{ .Name }}">{{ .Account.Handle .Name }}</a></td>
  <td>{{ with .Account }}{{ template "who" . }}{{ end }}</td>
  <td>{{ state .Account.State }}{{ if .Account.Problem }}<br><span class="muted">{{ .Account.Problem }}</span>{{ end }}</td>
</tr>
{{ end }}
</table>
{{ else }}
<p class="muted">Аккаунтов пока нет.</p>
{{ end }}
{{ if .AccountsEnabled }}
<p><a href="{{ .Base }}/accounts/new">Добавить аккаунт</a></p>
{{ else }}
<p class="muted">Сервер запущен без TELEGRAM_API_ID и TELEGRAM_API_HASH, аккаунты на нём не работают.</p>
{{ end }}

<h2>Боты</h2>
{{ if .Bots }}
<table>
<tr><th>Бот</th><th>ID</th><th>Webhook</th></tr>
{{ range .Bots }}<tr>
  <td><a href="{{ $.Base }}/bots/{{ .ID }}">@{{ .Username }}</a>{{ if .Name }} <span class="muted">{{ .Name }}</span>{{ end }}</td>
  <td class="id">{{ .ID }}</td>
  <td>{{ if .Webhook }}{{ .Webhook }}{{ else }}<span class="muted">нет</span>{{ end }}</td>
</tr>
{{ end }}
</table>
{{ else }}
<p class="muted">Ботов пока нет.</p>
{{ end }}
<p><a href="{{ .Base }}/bots/new">Добавить бота</a></p>

{{ if .ShowFeeds }}
<h2>Фиды</h2>
<p class="lead">Курсоры агентов по чатам: докуда прочитано и подтверждено. Чтение курсор не двигает, двигает подтверждение.</p>
{{ if .Feeds }}
<table>
<tr><th>Фид</th><th>Чат</th><th>Курсор</th><th>Догнал</th><th>Аренда</th><th></th></tr>
{{ range .Feeds }}<tr>
  <td>{{ .Name }}<br><span class="muted">аккаунт {{ .Account }}</span></td>
  <td class="id">{{ .ChatID }}{{ if .ThreadID }}<br>ветка {{ .ThreadID }}{{ end }}</td>
  <td>{{ if .CursorID }}{{ .CursorID }}{{ with .CursorDate }}<br><span class="muted">{{ .Format "2006-01-02 15:04" }}</span>{{ end }}{{ else }}<span class="muted">ещё не подтверждено</span>{{ end }}</td>
  <td>{{ if .CaughtUp }}да{{ else }}нет{{ end }}</td>
  <td>{{ if .Holder }}{{ .Holder }}{{ with .LeaseUntil }}<br><span class="muted">до {{ .Format "2006-01-02 15:04" }}</span>{{ end }}{{ else }}<span class="muted">свободен</span>{{ end }}</td>
  <td><a href="{{ $.Base }}/feeds/{{ .Name }}/delete">удалить</a></td>
</tr>
{{ end }}
</table>
{{ else }}<p class="muted">Фидов пока нет.</p>{{ end }}
{{ end }}

{{ if .ShowNotes }}
<h2>Заметки</h2>
{{ if .Collections }}
<table>
<tr><th>Коллекция</th><th>Записей</th><th>Последний номер</th><th>Последняя запись</th><th></th></tr>
{{ range .Collections }}<tr>
  <td>{{ .Name }}</td>
  <td>{{ .Count }}</td>
  <td>{{ .LastSeq }}</td>
  <td>{{ with .LastCreatedAt }}{{ .Format "2006-01-02 15:04" }}{{ end }}</td>
  <td><a href="{{ $.Base }}/notes/{{ .Name }}/clear">очистить</a></td>
</tr>
{{ end }}
</table>
{{ else }}<p class="muted">Коллекций пока нет.</p>{{ end }}
{{ end }}
{{ end }}
`

const deleteFeedPage = `
{{ define "content" }}
<p>Фид <b>{{ .Name }}</b> будет удалён вместе с курсором. Сообщения в Telegram не затрагиваются.</p>
<form class="stack" method="post" action="{{ .Base }}/feeds/{{ .Name }}/delete">
  <label>Для подтверждения введите имя фида
    <input name="confirm" autocomplete="off" required>
  </label>
  <button type="submit" class="danger">Удалить</button>
</form>
<p><a href="{{ .Base }}/accounts">Отмена</a></p>
{{ end }}
`

const clearNotesPage = `
{{ define "content" }}
<p>Все записи коллекции <b>{{ .Name }}</b> будут удалены, нумерация начнётся заново.</p>
<form class="stack" method="post" action="{{ .Base }}/notes/{{ .Name }}/clear">
  <label>Для подтверждения введите имя коллекции
    <input name="confirm" autocomplete="off" required>
  </label>
  <button type="submit" class="danger">Очистить</button>
</form>
<p><a href="{{ .Base }}/accounts">Отмена</a></p>
{{ end }}
`

const newAccountPage = `
{{ define "content" }}
{{ if not .AccountsEnabled }}
<div class="box">Сервер запущен без TELEGRAM_API_ID и TELEGRAM_API_HASH: аккаунт добавить нельзя.</div>
{{ else }}
<p class="lead">
  После входа аккаунт будет виден по @username (или по ID, если username нет), и под ним
  его называют инструменты. Номер, код и пароль уходят в Telegram и здесь не сохраняются и
  не пишутся в лог; сервер хранит только файл сессии.
</p>
<form class="stack" method="post" action="{{ .Base }}/accounts/new" autocomplete="off">
  <label>Номер телефона, с кодом страны
    <input name="phone" type="tel" autocomplete="tel" required autofocus>
  </label>
  <button type="submit">Прислать код</button>
</form>
{{ end }}
{{ end }}
`

const accountPage = `
{{ define "content" }}
<div class="box">
  {{ with .Account }}{{ if or .Name .Username }}{{ template "who" . }}{{ if .ID }}, ID {{ .ID }}{{ end }}: {{ end }}{{ end }}{{ state .Account.State }}.
  {{ if .Account.Problem }}<br><span class="muted">{{ .Account.Problem }}</span>{{ end }}
</div>

{{ $action := printf "%s/accounts/%s/login" .Base .Name }}
{{ if eq .Login.Stage "done" }}
<div class="box good">
  Вход выполнен. Аккаунт появится в списке под своим @username, как только загрузит список
  чатов, обычно за несколько секунд.
</div>
<p><a href="{{ .Base }}/accounts">К списку аккаунтов</a></p>

{{ else if eq .Login.Stage "code" }}
{{ if .Login.Notice }}<div class="box bad">{{ .Login.Notice }}</div>{{ end }}
<p>Telegram прислал код {{ .Login.CodeKind }}.</p>
<form class="stack" method="post" action="{{ $action }}" autocomplete="off">
  <input type="hidden" name="step" value="code">
  <input type="hidden" name="flow" value="{{ .Login.Flow }}">
  <label>Код
    <input name="code" type="text" inputmode="numeric" autocomplete="one-time-code" maxlength="16" required autofocus>
  </label>
  <button type="submit">Дальше</button>
</form>
{{ if .Login.NextKind }}
<form class="stack" method="post" action="{{ $action }}">
  <input type="hidden" name="step" value="resend">
  <input type="hidden" name="flow" value="{{ .Login.Flow }}">
  <p class="lead">Код не пришёл? Telegram может прислать его ещё раз: {{ .Login.NextKind }}.</p>
  <button type="submit">Прислать код иначе</button>
</form>
{{ end }}
<p><a href="{{ .Base }}/accounts/{{ .Name }}">Начать заново</a></p>

{{ else if eq .Login.Stage "password" }}
{{ if .Login.Notice }}<div class="box bad">{{ .Login.Notice }}</div>{{ end }}
<p>У аккаунта включена двухэтапная проверка.</p>
<form class="stack" method="post" action="{{ $action }}">
  <input type="hidden" name="step" value="password">
  <input type="hidden" name="flow" value="{{ .Login.Flow }}">
  <label>Облачный пароль
    <input name="password" type="password" autocomplete="current-password" required autofocus>
  </label>
  <button type="submit">Войти</button>
</form>
<p><a href="{{ .Base }}/accounts/{{ .Name }}">Начать заново</a></p>

{{ else if .Account.CanSignIn }}
<p class="lead">
  Аккаунт не вошёл в Telegram. Номер, код и пароль уходят в Telegram и здесь не сохраняются
  и не пишутся в лог. Ошибка в коде или пароле стоит одной попытки из трёх.
</p>
<form class="stack" method="post" action="{{ $action }}">
  <input type="hidden" name="step" value="phone">
  <label>Номер телефона, с кодом страны
    <input name="phone" type="tel" autocomplete="tel" required autofocus>
  </label>
  <button type="submit">Прислать код</button>
</form>

{{ else }}

{{ if .Found }}
<h2>Найден чат</h2>
<form method="post" action="{{ .Base }}/accounts/{{ .Name }}/access">
{{ template "rows" (rows .Forget .Found) }}
<p><button type="submit">Сохранить</button> <a href="{{ .Base }}/accounts/{{ .Name }}">Отмена</a></p>
</form>
{{ end }}

<h2>Доступ к чатам</h2>
<p class="lead">
  Чтение разрешает историю, поиск и файлы; запись включает чтение. Правило хранится по ID
  чата: название меняет владелец чата, ID остаётся.
</p>
{{ if or .Rules .Dialogs }}
<form method="post" action="{{ .Base }}/accounts/{{ .Name }}/access">
{{ if .Rules }}{{ template "rows" (rows .Forget .Rules) }}{{ else }}<p class="muted">Пока ни одного чата: отметьте нужные в списке диалогов.</p>{{ end }}
{{ if .Dialogs }}
<h2>Диалоги аккаунта</h2>
<p class="muted">Сначала чаты, у которых уже есть доступ, дальше остальные в порядке Telegram.</p>
{{ template "rows" (rows .Forget .Dialogs) }}
{{ if .More }}<p class="muted">И ещё {{ .More }}: уточните фильтр.</p>{{ end }}
{{ end }}
<p><button type="submit">Сохранить</button></p>
</form>
{{ else }}
<p class="muted">Пока ни одного чата, и список диалогов пуст.</p>
{{ end }}

<form class="inline" method="get" action="{{ .Base }}/accounts/{{ .Name }}">
  <label>Фильтр диалогов
    <input name="q" value="{{ .Filter }}" placeholder="название, @username или ID">
  </label>
  <button type="submit">Показать</button>
</form>
<form class="inline" method="post" action="{{ .Base }}/accounts/{{ .Name }}/refresh">
  <button type="submit" class="link">Обновить список диалогов</button>
  <span class="muted">если нового чата или бота ещё нет в списке</span>
</form>

<form class="inline" method="post" action="{{ .Base }}/accounts/{{ .Name }}/resolve">
  <label>Добавить по ссылке или ID
    <input name="ref" required placeholder="t.me/username, @username, t.me/c/123/45, t.me/+hash, -100…" size="40">
  </label>
  <button type="submit">Найти</button>
</form>
<p class="muted">
  По ссылке-приглашению сервер только смотрит: чат найдётся, если аккаунт уже в нём состоит.
  Вступать в чаты сервер не будет.
</p>
{{ end }}

<h2>Выход</h2>
<p><a href="{{ .Base }}/accounts/{{ .Name }}/remove">Выйти из аккаунта и удалить его с сервера</a></p>
{{ end }}
`

const removeAccountPage = `
{{ define "content" }}
<p>
  Сервер завершит сессию аккаунта <b>{{ .Account.Handle .Name }}</b>{{ with .Account }}{{ if .Name }} ({{ .Name }}){{ end }}{{ end }}
  в Telegram, удалит файл сессии и забудет его правила доступа{{ if .Rules }} ({{ len .Rules }}){{ end }}.
  Вернуть аккаунт можно только новым входом с кодом.
</p>
<form class="stack" method="post" action="{{ .Base }}/accounts/{{ .Name }}/remove">
  <label>Для подтверждения введите {{ .Account.Handle .Name }}
    <input name="confirm" autocomplete="off" required>
  </label>
  <button type="submit" class="danger">Выйти и удалить</button>
</form>
<p><a href="{{ .Base }}/accounts/{{ .Name }}">Отмена</a></p>
{{ end }}
`

const newBotPage = `
{{ define "content" }}
<p class="lead">
  Вставьте токен, который выдал BotFather. Сервер проверит его в Telegram и сохранит у себя
  в файле, доступном только ему. Больше токен нигде не показывается: бот виден по @username
  и ID.
</p>
<form class="stack" method="post" action="{{ .Base }}/bots/new" autocomplete="off">
  <label>Токен бота
    <input name="token" type="password" autocomplete="off" required autofocus>
  </label>
  <button type="submit">Добавить</button>
</form>
<p class="muted">
  Если у бота настроен webhook, его обслуживает другая программа: сервер покажет это и не
  будет читать очередь бота.
</p>
{{ end }}
`

const botPage = `
{{ define "content" }}
<div class="box">
  ID <span class="id">{{ .Bot.ID }}</span>{{ if .Bot.Name }}, {{ .Bot.Name }}{{ end }}.
  {{ if .Bot.Webhook }}<br>У бота настроен webhook ({{ .Bot.Webhook }}): его обслуживает другая программа, сервер не читает его очередь.{{ end }}
</div>

{{ if .Found }}
<h2>Найден чат</h2>
<form method="post" action="{{ .Base }}/bots/{{ .Bot.ID }}/access">
{{ template "rows" (rows .Forget .Found) }}
<p><button type="submit">Сохранить</button> <a href="{{ .Base }}/bots/{{ .Bot.ID }}">Отмена</a></p>
</form>
{{ end }}

<h2>Чаты бота</h2>
<p class="lead">
  У Bot API нет списка чатов бота. Сервер собирает его сам: спрашивает про диалоги
  аккаунтов (сначала личные чаты самих аккаунтов с ботом, потом группы и каналы) и смотрит
  очередь обновлений бота, ничего в ней не подтверждая. Чтение разрешает очередь и файлы,
  запись включает чтение.
</p>
<form class="inline" method="post" action="{{ .Base }}/bots/{{ .Bot.ID }}/discover">
  <span class="muted">
  {{ if .Search.Running }}Идёт поиск: проверено {{ .Search.Checked }} из {{ .Search.Total }}, найдено {{ .Search.Found }}. Обновите страницу, чтобы увидеть, как он идёт.
  {{ else if not .CheckedAt.IsZero }}Последний поиск: {{ .CheckedAt.Format "2006-01-02 15:04 MST" }}.
  {{ else }}Поиск ещё не проводился.{{ end }}
  {{ if .Search.Error }}Поиск остановился: {{ .Search.Error }}{{ end }}
  </span>
  {{ if not .Search.Running }}<button type="submit" class="link">обновить</button>{{ end }}
</form>
{{ if .QueueNote }}<p class="muted">{{ .QueueNote }}</p>{{ end }}

{{ if .BotChats }}
<form method="post" action="{{ .Base }}/bots/{{ .Bot.ID }}/access">
{{ template "rows" (rows .Forget .BotChats) }}
{{ if .BotMore }}<p class="muted">И ещё {{ .BotMore }}.</p>{{ end }}
<p><button type="submit">Сохранить</button></p>
</form>
{{ else if .Search.Running }}
<p class="muted">Чаты появятся здесь, когда поиск их найдёт.</p>
{{ else }}
<p class="muted">Чатов бота не найдено. Добавьте бота в группу или напишите ему из аккаунта и обновите поиск.</p>
{{ end }}

<h2>Добавить вручную</h2>
<form class="inline" method="post" action="{{ .Base }}/bots/{{ .Bot.ID }}/resolve">
  <label>Ссылка, @username или ID чата
    <input name="ref" required placeholder="@channel, t.me/channel, t.me/c/123/45, -100…" size="40">
  </label>
  <button type="submit">Найти</button>
</form>

<h2>Удаление</h2>
<p><a href="{{ .Base }}/bots/{{ .Bot.ID }}/remove">Удалить бота с сервера</a></p>
{{ end }}
`

const removeBotPage = `
{{ define "content" }}
<p>
  Сервер удалит токен бота <b>@{{ .Bot.Username }}</b> и забудет его правила доступа{{ if .Rules }} ({{ len .Rules }}){{ end }}.
  У BotFather токен останется действующим: если нужно, отзовите его там.
</p>
<form class="stack" method="post" action="{{ .Base }}/bots/{{ .Bot.ID }}/remove">
  <label>Для подтверждения введите @username бота
    <input name="confirm" autocomplete="off" required>
  </label>
  <button type="submit" class="danger">Удалить</button>
</form>
<p><a href="{{ .Base }}/bots/{{ .Bot.ID }}">Отмена</a></p>
{{ end }}
`

// rowsView is what the "rows" template is given: the rows, and where their "убрать"
// buttons post.
type rowsView struct {
	Forget string
	Rows   []chatRow
}

// pages are parsed once, each on top of the shared layout.
var pages = func() map[string]*template.Template {
	funcs["rows"] = func(forget string, rows any) rowsView {
		switch rows := rows.(type) {
		case []chatRow:
			return rowsView{Forget: forget, Rows: rows}
		case *chatRow:
			return rowsView{Forget: forget, Rows: []chatRow{*rows}}
		default:
			return rowsView{Forget: forget}
		}
	}

	base := template.Must(template.New("layout").Funcs(funcs).Parse(strings.TrimSpace(layout)))

	parsed := map[string]*template.Template{}
	for name, content := range map[string]string{
		"accounts":       accountsPage,
		"new-account":    newAccountPage,
		"account":        accountPage,
		"remove-account": removeAccountPage,
		"new-bot":        newBotPage,
		"bot":            botPage,
		"remove-bot":     removeBotPage,
		"delete-feed":    deleteFeedPage,
		"clear-notes":    clearNotesPage,
	} {
		parsed[name] = template.Must(template.Must(base.Clone()).Parse(content))
	}
	return parsed
}()
