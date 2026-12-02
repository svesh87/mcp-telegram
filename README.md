# mcp-telegram

An MCP server that reaches Telegram as any number of user accounts over MTProto and any
number of bots over the Bot API, and lets each of them touch only the chats it was given.

The point is where the decision lives. Which chats an account or a bot may read and write
is decided by the owner on the server's own page and kept next to the sessions. A caller
of the MCP tools holds no Telegram credentials and has no tool that changes the rules, so
there is no way to reach a chat except through this server, and no way through it except
past the rules.

## The access model

Every account and every bot has its own rules, one per chat, at one of two levels:

| Level | What it allows |
|---|---|
| read | history, search, chat info, downloads, the bot's update queue |
| write | everything read allows, and sending messages and files |

- Write implies read. Writing blind to a chat is not a thing anyone wants.
- A rule is kept by the chat's identifier, never by its title or username. A title is
  renamed by whoever owns the chat and a username can be given away; a rule that someone
  else could retarget by renaming their group is not a rule. The page shows titles, and
  stores the identifier.
- The identifiers are the ones a Telegram client shows: positive for people, negative for
  groups, `-100…` for supergroups and channels.
- One account's rules are not another's, and an account's rules are not its bots'.
- Writing is off entirely unless the server was started with `--allow-write`. With it,
  the writing tools are always registered, and a chat that is not allowed for writing is
  refused with a message saying so.
- A change on the page applies to the very next tool call. No restart.

The `telegram_access_lists` tool answers what is allowed without calling Telegram, so a
caller can find out before trying, and a refusal is not mistaken for a fault.

## Accounts and bots

An **account** is a Telegram user. It is added on the page with its phone number, the
code Telegram sends and the two-factor password if it has one, and nothing else: once
signed in it is known by its Telegram user. It is kept under the user's numeric
identifier, which nobody can change, and shown and addressed by its `@username`, or by the
identifier when the user has no username. Its rules are kept by the identifier too. Every
account has its own connection in the same process, and all of them share the application
credentials.

Until an account is signed in its user is not known, so it waits under a temporary name
(`new-…`) and moves under its identifier, rules and all, the moment Telegram says whose it
is. A session put in `accounts/` under any other name, such as one carried over by hand,
moves the same way when the server starts. If the user already has an account on the
server, the second session is signed out and dropped, and the first stays.

A **bot** is added on the page by pasting the token BotFather gave. The server asks
Telegram who the bot is (`getMe`) and from then on knows it by its numeric identifier and
shows and addresses it by its `@username`. The token is kept in a file readable by the
server alone and is never shown again, never logged and never part of an error.

The two differ in what they can do, not in rank:

- An **account** sees every chat its person sees, and reads history as far back as it
  goes.
- A **bot** sees only the chats it was added to, and the Bot API keeps no history at all:
  a bot can read a message only while it is waiting in the update queue. There is no bot
  history tool for that reason.
- A bot that has a webhook belongs to another program: `getUpdates` does not work for it,
  and taking the webhook down would break that program. The server shows the webhook's
  host on the page and leaves the bot's queue alone.

A connection that drops does not take the server down. The account is shown as broken on
the page, its tools answer with the reason, and it is connected again after a pause that
starts at five seconds and doubles up to five minutes. Other accounts and the bots carry
on.

## Tools

Every account tool takes a required `account`: the account's `@username`, the username
without the `@`, or its numeric user identifier. Every bot tool takes a required `bot`,
the bot's `@username`. Nothing is guessed, not even with one account: guessing whose name
to write in is exactly the mistake that cannot be taken back. A missing or unknown value is
refused with the list of valid ones, written as `@username (id)`.

An answer is JSON, sent once, as the text of the result. None of the tools declares an
output schema, so there is no `structuredContent` beside it: a client that showed both
would get every answer twice, and a batch at double its size.

Read:

| Tool | What it does |
|---|---|
| `telegram_access_lists` | every account and bot, its state, and the chats it may read and write |
| `telegram_user_chats` | the chats an account may read, with titles; without `account`, every account's, grouped |
| `telegram_user_chat_info` | one chat as the account sees it |
| `telegram_user_history` | a chat, or one thread of it, oldest message first, the whole of it if asked |
| `telegram_user_search` | text search inside one chat, or one thread of it |
| `telegram_user_topics` | the topics of a forum, with their ids, titles and latest messages |
| `telegram_user_media` | the attachment of a message as content: an image, a text, a PDF |
| `telegram_user_raw` | one message as Telegram sent it, for diagnosis: the decoded structure as JSON, nothing interpreted |
| `telegram_user_download` | save a file attached to a message |
| `telegram_bot_info` | the bot itself, which also proves its token works |
| `telegram_bot_chat_info` | one chat as the bot sees it |
| `telegram_bot_updates` | the messages waiting for the bot |
| `telegram_bot_download` | save a file the bot can see |
| `telegram_feed_create` | a cursor over a chat or a thread, from a date or a message on, up to an end if given |
| `telegram_feed_list` | every feed, its cursor, its lease, whether it caught up and whether its chat has anything new |
| `telegram_feed_read` | the next messages after a feed's cursor, under a lease; the cursor stays |
| `telegram_feed_ack` | move a feed's cursor up to a message, ending the lease |
| `telegram_feed_release` | end a feed's lease without moving the cursor |

Write, registered only with `--allow-write`:

| Tool | What it does |
|---|---|
| `telegram_user_send_message` | send text as the account |
| `telegram_user_send_file` | send a file as the account |
| `telegram_bot_send_message` | send text as the bot, plain or in Telegram's HTML; answers `message_id` |
| `telegram_bot_edit_message` | replace the text of a message the bot sent |
| `telegram_bot_pin_message` | pin a message, silently unless asked |
| `telegram_bot_unpin_message` | unpin a message, or the latest pinned one |
| `telegram_bot_send_file` | send a file as the bot |
| `telegram_bot_send_album` | send up to ten files as one message |
| `telegram_feed_delete` | delete a feed and its cursor |
| `telegram_feed_split` | replace a feed by date slices that can be read in parallel |
| `telegram_feed_merge` | put slices that caught up back together into one feed |

A bot can keep a digest in a channel: post it formatted, edit it in place as it grows, pin
it. Each of these acts only in chats on the bot's write list.

- `telegram_bot_send_message(bot, chat_id, text, reply_to_message_id?, parse_mode?,
  disable_link_preview?)` and `telegram_bot_edit_message(bot, chat_id, message_id, text,
  parse_mode?, disable_link_preview?)`. `parse_mode` is `HTML` or left out for plain text.
  The HTML is checked before anything is sent, against the subset Telegram reads: `b`
  (`strong`), `i` (`em`), `u` (`ins`), `s` (`strike`, `del`), `a href`, `code` (with a
  `language-…` class inside `pre`), `pre`, `blockquote` (`expandable`), `tg-spoiler`
  (`span class="tg-spoiler"`), and the entities `&lt;`, `&gt;`, `&amp;`, `&quot;` and
  numeric ones. An unknown tag, an unclosed or crossed one, an attribute a tag does not
  take, a tag inside `code` or `pre`, a bare `<` or `&` is refused with what and where. A
  text longer than 4096 characters once the tags are taken out (counted as Telegram counts,
  in UTF-16 units) is refused with its length, plain or formatted. `disable_link_preview`
  is true by default with `parse_mode` and false without. An edit to the text the message
  already has answers `unchanged: true` rather than an error.
- `telegram_bot_pin_message(bot, chat_id, message_id, silent?)` pins without notifying the
  members unless `silent` is false; `telegram_bot_unpin_message(bot, chat_id, message_id?)`
  unpins one message, or the latest pinned one. The bot needs the right to pin in the chat.

The tools are registered whether or not any account or bot exists yet. Accounts and bots
come and go on the page while the server runs, and a tool list that changed under an
agent's feet would serve it worse than a tool that says there is nobody to act as yet.

A file to send is given either as a path on the machine running the server or as
`content_base64` with a `file_name`. Both exist for a reason: a path is what an operator
has at hand, and content is what a script has, and a script does not have to hand its
documents to a container to send them.

An album is one message rather than several because that is what a person can forward on
in one piece. Telegram takes at most ten files per album and shows one caption for the
whole of it.

Every message comes back with its identifier, date, author, text, the names and sizes of its
attachments, and what it replies to. The text is the text as written, without Telegram's
formatting: bold and italic are decoration, and leaving them out keeps the text easy to match
against. An address hidden behind words is not decoration, so those come back separately as
`links`, and a service message carries what it points at, which is the whole meaning of
"pinned a message". A history read paginates for as long as it takes
and answers in reading order, so a year of one chat is one call.

Which messages a history read returns depends on what bounds it:

| Given | Returns | `order` |
|---|---|---|
| nothing | the whole chat | `latest` |
| `limit` | the latest `limit` messages | `latest` |
| `since` or `min_id`, no `limit` | everything after that point | `latest` |
| `since` or `min_id` and `limit` | the first `limit` messages after that point | `first_after` |

The last is a read forward, for a reader catching up from where it was: it walks from the
point towards the newest message (`offset_date` finds where a date begins, then pages with
a negative `add_offset`) and answers with `has_more` and `next_min_id`, the last message
returned; passing that as `min_id` reads the next batch. It works the same in a thread.

A message also carries `thread_id` when it belongs to a thread: its forum topic, or the
post whose comments it is part of. That is how topics are told apart in a plain history
read. And it carries a `link` that opens it in a Telegram client, when its chat has links:
`https://t.me/<username>/<id>` for a public group or channel, `https://t.me/c/<number>/<id>`
for a private one, with `?thread=<thread_id>` for a message in a topic.

### Rich messages and what could not be read

A rich message keeps its content as a tree of blocks (headings, lists, tables, quotes, the
way an Instant View page is built) in the message's `rich_message` field, and its plain
text string is empty. An account's reads and a bot's both flatten the blocks into the
ordinary `text`, by the same code, so a caller reads such a message like any other:

| Block | In the text |
|---|---|
| a paragraph, a title, a heading of any level, a footer | a line of its own |
| an ordered list | lines `1. …`, numbered as the message says (its start, an item's own label or value) |
| an unordered list | lines `- …`; a checklist item is `- [ ] …` or `- [x] …` |
| a table | its title, then one line a row, the cells joined by ` \| ` |
| a quote | lines behind `> `, and who said it under `— ` |
| code, a formula | as it is |
| a photo, a video, a file | its caption; the file itself is in `attachments` |
| a row of buttons | `[label] [label]` |

Top-level blocks are set apart by an empty line; what is nested in a list item is indented
under it. Formatting is dropped as it is for an ordinary message, and the address behind
linked words or a button goes to `links`. The photos and files a rich message carries are
listed in `attachments` with their kind, name and size; `telegram_user_media` and
`telegram_user_download` do not fetch them yet, since both read the message's own
attachment only. Where a message has both the plain string and blocks, the string is the
text.

Telegram may send only the start of a long rich message with a history page. The rest is
read within the same call (`messages.getRichMessage`, one message a request, paced like
the pages), for a history read in either direction and for a search. If that fails, the
part that came is the text and `not_read_reason` says the message is not whole and why; once
Telegram asks to wait, the remaining partial messages of that read are left as parts
rather than asked for.

A message comes back with `not_read_reason` (`nr` in the compact shape) whenever something
of it was not handed over, so that an empty message is never just an identifier and a date:

- `nothing readable in this message: constructor message, fields set: from_id, restriction_reason`
  for a message with no text, no attachment and no rich content: the constructor Telegram
  sent and the optional fields it filled. From a bot it reads
  `nothing readable in this message: fields set: from, location`: the fields of the Bot
  API's message, which is how a location, a poll or people joining show up, since a bot's
  reads name only text and files;
- `rich message content left out of the text: pageBlockMap, pageBlockUnsupported (2)` for
  blocks this server has no plain form for (maps, embedded pages and posts, related
  articles, channel cards, anything Telegram marks unsupported or adds later);
- `only a part of this rich message came with the read, and reading the rest failed: …`.

`telegram_user_raw(account, chat_id, message_id)` shows such a message as Telegram sent
it: the structure the MTProto library decoded, as JSON, with every constructor named under
`@type` and the fields under the library's names. Empty fields are left out and binary
ones (photo previews, file references) come as their length, `{"bytes": 29}`. It is held
to the same reading rules as the history, takes a link to the message in `chat_id`, and
caps its answer with `max_bytes` (1024 to 40960, the default): a message that does not fit
comes as the start of its JSON in `message_start`, with `"truncated": true` and the full
size in `bytes`. It does not read the rest of a partial rich message: it shows what a
history page carries.

A bot's reads (`telegram_bot_updates`) get the same text. The Bot API sends a rich message
as JSON in a `rich_message` field of its own, with other names for the same blocks; they
are turned into the blocks above and flattened by the same code. Three things differ,
because the form does:

- the files sit inside the blocks (`photo`, `document`, `video`, `audio`, `animation`,
  `voice_note`) and are listed in `attachments` from there, with the `file_id`
  `telegram_bot_download` takes;
- a list does not say whether it is numbered: it is when any item carries a label, a value
  or a kind of numbering, and the label is then what stands before the item (`1.`, `a.`,
  `•`); otherwise the items are `- …`;
- there is no partial rich message and nothing to read the rest of. A block or a text of a
  type this server does not know is named in `not_read_reason` as `block "…"` or
  `text "…"`.

### Topics and threads

A forum is a supergroup split into topics. `telegram_user_topics` lists them, every page
of them, with the id, title, the latest message and its date, and the unread count; a chat
that is not a forum is refused with a message saying so.

`telegram_user_history` and `telegram_user_search` take an optional `thread_id`: a topic's
id, or the id of a message whose comments or replies are wanted. The history of a thread
is read as the replies to its first message (`messages.getReplies`), with the same pages,
order and bounds (`since`, `limit`, `min_id`, `offset_id`) as a whole chat; a search in a
thread carries the thread's top message (`top_msg_id`). Access is decided by the chat, as
always: a thread of an allowed chat is allowed.

The reading account tools take a t.me link in `chat_id` as well as an identifier, so a
thread can be read straight from a link someone sent:

| Link | Reads |
|---|---|
| `https://t.me/example_forum/8` | the thread of message 8: topic 8 in a forum, the comments under post 8 in a channel |
| `https://t.me/example_forum/8/352310` | topic 8 (the message is only where the link points) |
| `https://t.me/c/1234567890/33422` | the thread of message 33422 in a private supergroup |
| `…?thread=8` | topic 8 |
| `@example_forum`, `https://t.me/example_forum` | the whole chat |

`thread_id`, when given, wins over the thread a link names. A username is looked up in the
account's own dialogs first, and with `contacts.resolveUsername` only when it is not
there; either way the rule that applies is the rule for the chat it leads to. Invite links
are not taken here. The writing tools take the identifier only: a message sent by a link to
a topic would land outside the topic, which is not what anyone sending by that link means.

The bot's update queue is filtered too: anyone can write to a bot, so messages from chats
the bot may not read are dropped and only counted.

The download tools appear only when `--download-dir` is set. Files land there under a name
built from the chat and message identifiers, and the name from Telegram is stripped to
its last element and to safe characters: a message must not be able to decide where on
disk this server writes.

### Attachments

Every attachment in an answer says what it is: `kind` (photo, document, video, voice,
audio, sticker, animation, and the like; other media by their own name, such as `story`,
`dice` or `paid_media`), `file_name`, `mime_type`, `size`, and `width`, `height` and
`duration` when Telegram gives them.

`telegram_user_media(account, chat_id, message_id)` hands one attachment over as content,
without writing anything to disk; `chat_id` may be a link to the message, which then names
the message too. The account has to be allowed to read the chat.

| Attachment | Comes back as |
|---|---|
| a photo | an image: the largest size Telegram has that is at most 1600 px on its long side |
| an image file (`image/*`) | an image; over 5 MB or 2000 px it is made smaller, to at most 1600 px, as a JPEG at quality 85 |
| text, JSON, CSV, XML | text, the first 200 KB, marked when cut |
| a PDF | its text first (the first 200 KB), then the file as an embedded resource of type `application/pdf` when it is at most 10 MB |
| anything else | a refusal that says what it is |

A first text block always says what came: chat, message, the attachment's metadata, and
whether the content was made smaller or cut. At most 10 MB are downloaded per call (25 MB
for a PDF), through the same pacing and flood handling as every other request, within
three minutes. Every failure answers with words: a download that runs out of time says so,
and a failure deep in decoding a picture or a PDF is an error like any other. Images are
made smaller with the standard library alone: JPEG, PNG and GIF can be; a WebP small
enough is passed on as it is, and a large one refused.

Not every client can read an embedded PDF, so its text comes first, pulled out on the
server with the standard library alone (`internal/pdftext`): objects, object streams and
`FlateDecode` streams are read, the pages walked in the order of the page tree, and the
strings of `Tj`, `TJ`, `'` and `"` collected, decoded through each font's `ToUnicode` map
(single codes and ranges, one- or two-byte codes, which is how Cyrillic and Serbian Latin
PDFs carry their text). A one-byte font without that map is read through the glyph names of
its `/Encoding` `/Differences` (the Adobe glyph names of Latin, Latin Extended-A and
Cyrillic, `afii` and newer ones, and `uniXXXX`), and past those as the standard Western
encoding. Lines follow the text moves. The block says "text extracted, N pages", or "no
extractable text" for a scan, or that the file is encrypted. A file whose fonts give no way
from glyphs to characters (two-byte codes without a map, glyph numbers, unknown names)
comes out as noise; when more than half of the shown codes had no known text, or less than
60% of what came out is letters, digits, spaces and punctuation, no text is answered and the
block says "text not extractable: fonts without a Unicode map (needs OCR or a PDF-capable
reader)". The PDF itself is still embedded when it is at most 10 MB.

### Feeds

Feeds are for agents that read chats on a schedule and go on next time from where they
stopped. They are this server's own data, kept in the session directory; nothing of them
goes to Telegram.

A **feed** is a cursor over one chat, or one thread of it, read forward from a start (a
date, or after a message):

- `telegram_feed_create(feed, account, chat_id, thread_id?, start? | start_min_id?, end?)`.
  The name is up to 48 lowercase letters, digits and dashes. Creating the same feed again
  changes nothing; the name with another chat, start or end is refused. The account must be
  allowed to read the chat. `end` (a date or RFC 3339, not included) bounds the feed: see
  below.
- `telegram_feed_read(feed, limit?, lease_minutes?, holder?)` answers the next `limit` (at
  most 500, default 100) messages after the cursor, oldest first, with `has_more` and
  `last_id`, through the same forward read, pacing and `incomplete` as the history tool.
  **It does not move the cursor.** It takes a lease for the holder (15 minutes unless
  said); a feed leased by another holder whose lease is alive is refused as busy, so runs
  in parallel take other feeds. The account's access is checked on every read, since the
  rules can change between runs. A read that fails gives the lease back.
- `telegram_feed_ack(feed, up_to_id, holder?)` moves the cursor up to a message and ends
  the lease. The cursor never goes back, and never past the last message the read handed to
  that holder: acknowledging what nobody read would skip it.
- `telegram_feed_release(feed, holder?)` ends the lease without moving the cursor, so the
  next read gets the same messages.
- `telegram_feed_list(with_remaining?)` shows every feed: account, chat and `chat_title`,
  thread and `thread_title`, `end` when bounded, the cursor and its date, the lease and
  until when, `caught_up` and `has_new`. A feed made with `start_min_id` shows that
  message as its cursor until the first acknowledgement moves it, since the feed starts
  after it; one made with a date has cursor 0 until then.

  `caught_up` is not refreshed between reads, so it does not say that nothing came since;
  `has_new` does. It says whether the chat, or the thread, has a message after the cursor
  (or after the start, before the first acknowledgement), from the newest message there:
  the top message of each dialog, asked for every chat of an account in one request
  (`messages.getPeerDialogs`), and for a thread a history page of one message
  (`messages.getReplies`), one request per thread. Both go through the pacing below and
  are reused for a minute, so a list asked every minute by several runs asks Telegram about
  once a minute. A bounded feed that caught up has nothing new, whatever comes later.
  `has_new` is left out when it cannot be told: the account gone, the chat no longer
  allowed, Telegram failing, or the newest message of a bounded feed's chat past its `end`
  (the messages after the cursor may all be past it as well).

  With `with_remaining: true` the list also gives `remaining`; it is
  off by default, since it costs up to three Telegram requests per feed, and a list asked
  every minute by several runs had the account wait out flood limits. `remaining` is how
  many messages are after the cursor (or from the start, before the first
  acknowledgement) and before `end`, counted without
  reading them. A search with an empty query answers the size of the whole chat whatever
  its bounds, so the count comes from history pages of one message instead
  (`messages.getHistory`, `messages.getReplies` for a topic): such a page carries
  `offset_id_offset`, the position of its message in the whole history. One page at the
  cursor (or at the start), one past the newest message, and one at `end` when there is
  one; the distance between the positions is the count, whichever end Telegram counts from.
  The pages go through the same pacing as every read, and a count is reused for a minute
  (asked again at once when the cursor moves), so a list asked often does not ask Telegram
  as often. `remaining` is left out when it cannot be had: the account gone, the chat no
  longer allowed, Telegram failing or answering without a position. A
  feed is caught up only once a read reached the newest message and everything that read
  handed over was acknowledged (or a read found nothing after the cursor); a read that hands
  over newer messages makes it false again. `telegram_feed_delete(feed)` needs
  `--allow-write`.

A **bounded feed**, one with an `end`, is one slice of a chat. One big forum topic can be
split into date slices (`start` 2025-01-01 and `end` 2025-04-01, then `start` 2025-04-01 and
`end` 2025-07-01, and so on; `start_min_id` works with `end` too), each read by its own run
in parallel. A read of it never answers a message dated at or after `end`; the read that
gets there answers `has_more: false` and `at_end: true`, so once that batch is acknowledged
the feed is caught up, and stays so whatever is written in the chat later. A batch cut by
`max_bytes` before the end has `has_more: true` and no `at_end`.

Slices are made and put back together by two tools, both with `--allow-write`, and each
changes the feeds file in one write: all of it or none of it.

- `telegram_feed_split(feed, at)` replaces a feed by slices named `<feed>-1` to `<feed>-N`,
  one more than the dates in `at` (a list of dates or RFC 3339 timestamps, earliest first;
  a single string with commas is read as a list). `<feed>-1` goes on from the feed's cursor
  (or its start) and ends before `at[0]`; each next slice starts at the date the one before
  it ends at; the last starts at the last date and ends where the feed did, which is never
  unless the feed was bounded. The slices carry the feed's account, chat, thread and titles.
  Refused, and nothing changes, while the feed is under a live lease, when a slice name is
  taken by another feed or would be longer than a name may be, and unless the dates grow
  strictly, come after where the feed stands and before its `end`. Where the feed stands is
  the date of its cursor, or its start date, or, for a feed made with `start_min_id` that
  acknowledged nothing yet, the date of that message as the account reads it
  (`messages.getMessages`); when that cannot be had the first date is not checked against
  it.
- `telegram_feed_merge(feeds, name?)` replaces slices by one feed that goes on from the
  newest of their cursors: a feed with `start_min_id` and the cursor both at the last
  message the slices acknowledged, caught up, unbounded unless every slice was bounded (then
  it ends at the latest `end`). It is what one did by hand before: a new feed that starts
  after the tail's cursor. The slices are deleted. Refused, and nothing changes, unless
  there are at least two, all of the same account, chat and thread, all caught up (read to
  their end, or to the newest message, and acknowledged: merging one that is behind would
  skip what it did not read), and none under a live lease. `name` is by default what the
  slices' names have in common once the `-N` of each is taken off (`forum-1`, `forum-2` make
  `forum`), and refused when they have nothing in common; a name taken by a feed that is not
  one of the slices is refused.

A feed read names what it reads: `chat_title` from the account's dialogs, and for a forum
topic `thread_title`, asked of Telegram once (`messages.getForumTopicsByID`) and
remembered. Both are kept with the feed and refreshed on every read.

A run that dies half way leaves the cursor where it was and its lease runs out, so the
next run reads the same messages again instead of skipping them.

A feed read answers in the **compact** shape unless `format: "full"` is asked for, and
`telegram_user_history` and `telegram_user_search` take `format: "compact"` too (their
default stays `full`). Some clients keep a large tool answer in a file and show the model
only its start, so a batch has to be small enough to be read whole:

```json
{"feed": "forum-cases", "count": 2, "has_more": true, "last_id": 352312, "format": "compact",
 "link_base": "https://t.me/example_forum/", "link_thread": 8,
 "messages": [
  {"i": 352311, "d": "10-31T08:07", "a": "Мария", "t": "Кто открывал счёт с ВНЖ?", "att": ["photo 1280x960"]},
  {"i": 352312, "d": "10-31T08:14", "a": "Олег", "t": "В Raiffeisen, вот форма", "r": 352311,
   "att": ["doc spisak.pdf 1.2MB"], "u": ["https://www.raiffeisenbank.rs/forma"]}
 ]}
```

`i` is the message id, `d` its date in UTC to the minute, `a` the author's name (at most 24
characters), `t` the text, `r` what it answers, `rq` the start of that message (150
characters) when it is not in the same answer, `th` its thread when that differs from the
one read, `att` its attachments in a few words, `u` the addresses hidden behind words, `nr`
the reason something of the message was not read (`not_read_reason` in the full shape), and
a service message is `{i, d, s}`. Author ids, usernames, edit dates and per-message links are
left out; a link is `link_base` + `i`, with `?thread=` + `link_thread` when there is one.

`rq` is what makes an answer readable when its question came in an earlier batch. The
replied messages missing from a batch are read in one request per batch (at most 50,
through the same pacing as everything else); one that is gone, or a lookup that fails,
just leaves `rq` out.

A feed read also stops before its answer grows past `max_bytes` (1024 to 40960, 40960
unless asked for less), whatever its `limit`; the cap is on the whole answer, the fields
around the messages included, and says so with `has_more` and `last_id`:
what did not fit is read next time, and cannot be acknowledged before it is. A client whose
tool output is cut shorter asks for less, say 20000. `telegram_user_history` and
`telegram_user_search` take `max_bytes` too: 40960 by default in the compact shape, no cap
in the full one unless given; an answer cut to it says `trimmed`, a read of the latest keeps
the newest messages and gives `next_offset_id` to go further back, a read forward keeps the
first and gives `next_min_id`. For a hundred messages of an ordinary forum topic the compact
shape is about 29 KB against 47 KB in full; without the text, which both keep whole, it is
9 KB against 26 KB.

The schemas of the tools say what their lists hold: `files` of `telegram_bot_send_album` is
an array of objects, `at` of `telegram_feed_split` and `feeds` of `telegram_feed_merge` are
arrays of strings, so a client that follows a schema to the letter sends the right thing.

The accounts page shows the feeds (cursor and its date, `end` when bounded, whether caught
up, the lease), can delete a feed after its name is typed, and merges the feeds ticked in
the list, under the name typed or by default what their names have in common, with the same
refusals as `telegram_feed_merge`; a refusal is shown on the page and changes nothing.

### Not asking Telegram too fast

A long read is hundreds of requests in a row, and Telegram answers a client that asks too
fast with `FLOOD_WAIT`: wait so many seconds. Every account goes through a pacer of its own,
kept across reconnections, that does two things:

- the requests a read pages through (`messages.getHistory`, `getReplies`, `search`,
  `getForumTopics`, `getDialogs`), the ones a read makes on the side (`getMessages`,
  `getForumTopicsByID`, `getRichMessage`) and the one a feed list makes to tell `has_new`
  (`getPeerDialogs`) are spaced out to three a second, with a burst of three,
  so a long read does not ask too fast in the first place. Other requests are not held;
- a `FLOOD_WAIT_X` or `FLOOD_PREMIUM_WAIT_X` is waited out, X seconds and a little jitter,
  and the request asked again, as long as the waiting for one request stays under two
  minutes and the caller is still there. Beyond that the request fails with "Telegram asks
  to wait N s". Each wait is one line in the log: the account, the method and the seconds,
  nothing of what was asked.

A history read that Telegram cuts short that way does not throw away what it read: it
answers with the messages so far and `"incomplete": true`, the reason, `next_offset_id` (pass
it as `offset_id` to go on further back) and `next_min_id` (the newest message read, to pass
as `min_id` next time and read only what is newer).

## The pages

Everything about accounts, bots and access is done on the server's pages, under
`--public-url`. They are plain server-rendered forms, with no script and nothing loaded
from elsewhere, and their text is in Russian: they are read by one person, the owner.

| Page | What it is for |
|---|---|
| `/` | redirects to `/accounts` |
| `/accounts` | every account (its @username, who is signed in by name, never by phone, and the state of its connection) and every bot |
| `/accounts/new` | add an account: its phone number, then the code and the password |
| `/accounts/<id>` | the account's sign-in while it is not signed in; once it is, its rules and its dialogs |
| `/accounts/<id>/remove` | sign the account out and delete it, after typing its @username or id |
| `/bots/new` | add a bot by its token |
| `/bots/<id>` | the chats the bot is in, with their rules, and its webhook if it has one |
| `/bots/<id>/remove` | delete the bot's token and rules, after typing its @username |

On an account's page the rules come first, what may be written before what may only be
read, each by title. Below them are the account's dialogs as the owner sees them in their
own client, with a filter: the ones that already have a rule on top, marked, with their
mode; then the rest, most recent first. Every row has none, read or write, and every row
with a rule has an "убрать" button that takes it away in one click. The dialog list is read
when the account connects; "обновить список диалогов" reads it again, for a chat joined or a
bot started since. A chat can also be added by:

- `t.me/username`, `t.me/username/55`, `t.me/username/8/55` (a message in topic 8) or
  `@username`, looked up with
  `contacts.resolveUsername`;
- `t.me/c/1234567890/55`, a link to a message in a private group or channel, which is
  chat `-1001234567890`;
- `t.me/+hash` or `t.me/joinchat/hash`, an invite link, looked at with
  `messages.checkChatInvite`. It finds the chat only if the account is already in it: the
  server never joins a chat;
- the identifier itself.

The chat found is shown with its title, kind and identifier before anything is stored.

A rule keeps the chat's title and kind beside its identifier, for showing only. The kind
comes from Telegram, because a `-100…` identifier alone cannot tell a supergroup from a
channel, and both are brought up to date from every dialog list an account reads and from
every page that shows the chats, so `telegram_access_lists` and the pages call a
supergroup a group.

A bot has no list of its chats: the Bot API has no such call. The bot's page shows one
anyway, put together by the server from two places:

- the dialogs of the accounts that are signed in, each one asked about through the Bot
  API. First the accounts' own users, since the owner talks to the bot from them
  (`getChat`, which answers for a person the bot has met, typically one who started it),
  then the groups and channels the accounts are in (`getChatMember` for the bot: a member,
  an administrator, the creator or a restricted member still in the chat count; one who
  left or was banned does not), then the other people the accounts talk to. The bot itself,
  other bots and Telegram's own accounts (service notifications 777000 and 42777, Replies,
  BotFather, users marked as support) are never asked about: `getChat` answers for them
  too, and they are not chats of the bot. An older list is cleaned of them when it is
  read. That is a request per dialog, so
  it runs in the background at twenty requests a second, waits when Telegram asks it to
  slow down (429 with `retry_after`), and the page says how far it got. It starts by
  itself when the page is opened and the last search is missing or more than an hour old;
  "обновить" starts it at once;
- the bot's own update queue (messages, channel posts, `my_chat_member` and the like),
  read when the page is opened without confirming anything: `getUpdates` goes out with no
  offset, so whatever is waiting stays waiting for `telegram_bot_updates`. A bot with a
  webhook has no queue to read, and the page says so; the search through the accounts
  still works.

The list is kept in `<session-dir>/bots/<id>.chats.json` with the time of the last search.
The bot's chats are shown the same way as an account's dialogs: the ones with a rule on
top, then the rest, each with a switch, and "убрать" on the ones with a rule. A chat no
search found can still be added by its identifier or the link or @username of a public
chat. Before a chat is given to a bot the server asks Telegram (`getChat`) whether the bot
sees it, and refuses the ones it does not: a rule for a chat the bot is not in would look
like access and work like nothing.

Removing an account signs it out on Telegram's side (`auth.logOut`), deletes its session
and forgets its rules. If Telegram cannot be reached, the account is removed anyway and
the page says the session may still be listed among the account's active sessions.
Removing a bot deletes its token and forgets its rules; the token stays valid at BotFather
until it is revoked there.

Every change is logged: who made it (the Cloudflare Access e-mail when there is one),
whose rule it was, the chat's identifier, and the mode before and after. Never a message,
a phone number or a token.

### Who can open the pages

The pages change what the tools may do, so they are guarded harder than the tools:

- the same bearer as `/mcp`, checked in the `Authorization` header. It is meant to be
  added by the gateway in front, and it is never put into a link, a form or a page;
- a form posted from another site is refused (`Sec-Fetch-Site`, then `Origin`, with the
  public address trusted as well as the `Host` header);
- every page is sent with `Cache-Control: no-store`, `Referrer-Policy: no-referrer`,
  `X-Content-Type-Options: nosniff` and a content security policy that allows nothing but
  inline styles and forms back to the server itself;
- optionally, a Cloudflare Access token issued to one of the owner's e-mail addresses.

The last one is for a server behind Cloudflare Access, where agents reach `/mcp` with a
service token. It is the second lock: if a policy in Access is ever widened by mistake, the
pages still open only for the e-mails named here. With all three of `--access-team-domain`,
`--access-aud` and `--access-email`, every page (everything except `/mcp` and `/healthz`)
needs a `Cf-Access-Jwt-Assertion` header holding a token that:

- is signed with RS256 by a key published at `https://<team>/cdn-cgi/access/certs`. Keys
  are cached, and fetched again on an unknown key identifier at most once a minute;
- has `aud` containing the application's AUD tag and `iss` equal to `https://<team>`;
- is within `exp` and `nbf`, with thirty seconds of leeway;
- carries an `email` claim from the allowed list. A service token's JWT has a
  `common_name` and no e-mail, and is refused.

The check uses the Go standard library only. A refused request gets a bare 403; the reason
goes to the log.

### Signing in

The account's sign-in runs on the connection the server already holds for that account, so
no second client ever opens its session file, and the account works as soon as its dialog
list has loaded. The phone number and the code hash are kept in memory for one attempt
only, tied to a random identifier that expires after ten minutes; the password is passed to
Telegram and dropped. None of it is logged.

A mistyped code or password costs one attempt, not the whole sign-in: each is asked again,
up to three times. When the code does not arrive, the page offers to send it another way
(SMS or a call) if Telegram offers one.

If Telegram answers `AUTH_RESTART`, an earlier attempt died half way and Telegram refuses
new codes until the temporary key it was tied to is gone. That key is in the account's
session file, and an unauthorised session file is worth nothing, so the server drops the
account's connection, moves the file aside as `user.session.replaced-<time>` and connects
again with a fresh one. The owner only has to send the code again.

The same sign-in exists as a command, for when the code does not come through the page or
a session has to be made somewhere else:

```sh
export TELEGRAM_API_ID=… TELEGRAM_API_HASH=…
mcp-telegram login --session-dir ~/.local/share/mcp-telegram
```

It signs a new account in and writes `<session-dir>/accounts/<user id>/user.session`; an
attempt that does not finish leaves nothing behind, and a user who already has an account
there is not filed over it. The server reads its accounts when it starts, so restart it
afterwards.

## Configuration

Environment:

| Variable | What it is |
|---|---|
| `MCP_AUTH_TOKEN` | the bearer for `/mcp` and the pages; required |
| `TELEGRAM_API_ID`, `TELEGRAM_API_HASH` | the application credentials, shared by every account; both or neither, and without them the server runs bots only |

Flags:

| Flag | Default | What it does |
|---|---|---|
| `--public-url` | none, required | the absolute address the pages are reached at, e.g. `https://tg.example.com`, with any path prefix a proxy strips |
| `--session-dir` | none, required | where account sessions, bot tokens and the access rules live |
| `--address` | `127.0.0.1:8815` | where to listen |
| `--allow-write` | off | register the writing tools |
| `--download-dir` | none | where downloaded files go; without it there are no download tools |
| `--access-team-domain` | none | Cloudflare Access team domain, e.g. `example.cloudflareaccess.com` |
| `--access-aud` | none | the Access application's AUD tag |
| `--access-email` | none | comma-separated e-mail addresses allowed on the pages |
| `--version` | | print the version |

The three `--access-*` flags go together: all of them or none.

The server refuses to start rather than start half-configured: without `MCP_AUTH_TOKEN`,
`--public-url` or `--session-dir`, with one of the two application credentials, with some
but not all of the `--access-*` flags, with an access file or a bot file it cannot read,
or with accounts on disk and no application credentials.

The session directory holds everything the server keeps, and everything in it is a
secret. Back it up as one:

```
<session-dir>/
  access.json                       the rules, written through a temporary file and a rename, 0600
  accounts/<user id>/user.session   one per account, 0600
  bots/<id>.json                    one per bot, with its token, 0600
  bots/<id>.chats.json              the chats found for the bot, with the time of the search, 0600
  feeds.json                        the feeds, their cursors and leases, 0600
```

Every page links and redirects through `--public-url`, because behind a proxy that strips
a prefix the request alone does not say where the page is. The pages are served at the
root of the server either way; `--public-url` only says how the browser reaches them.

## Upgrading from v1

v2 takes the notes out and adds to the feeds.

- The notes are gone: `telegram_notes_append`, `telegram_notes_read`,
  `telegram_notes_collections`, the `source_feed` that went with them, and the notes on the
  accounts page. A pipeline whose runs wrote digests for each other keeps that stream
  somewhere made for it, for example a task in a task tracker, with its documents and
  journal.
- The `notes/` directory in the session directory is neither read nor touched any more.
  Take what is worth keeping out of it and delete it by hand.
- `telegram_feed_list` answers `has_new` by default, and its `cursor_id` for a feed made
  with `start_min_id` is that message until the first acknowledgement, instead of 0.
- `telegram_feed_split` and `telegram_feed_merge` are new, with `--allow-write`, and the
  accounts page merges feeds too.

Nothing else changes: `feeds.json`, the access rules, the sessions and the bots are read as
v1 left them.

## Upgrading from v0.2

v1 changes how accounts, bots and access are configured, and keeps nothing of the old way.

- `--identities` and `--transport` are gone; the server speaks streamable HTTP only, and
  stdio is gone with them. `/login` is gone too: signing in is on `/accounts/new`.
- `--public-url` is required.
- The four lists `TELEGRAM_USER_READ_CHATS`, `TELEGRAM_USER_WRITE_CHATS`,
  `TELEGRAM_BOT_READ_CHATS`, `TELEGRAM_BOT_WRITE_CHATS` and `TELEGRAM_BOT_TOKEN` are gone.
  If any of them is still set, the server refuses to start and says so.
- Every account tool needs `account` and every bot tool needs `bot`.
- `telegram_bot_updates` reports filtered messages as `skipped_not_allowed`.
- Answers carry their JSON as text only, without `structuredContent`.

To move over:

1. Write down the chat identifiers in the old lists. Then remove the lists and
   `TELEGRAM_BOT_TOKEN` from the environment.
2. Move the session into an account of its own, owned by the user the container runs as
   and readable by it alone:
   `<session-dir>/user.session` → `<session-dir>/accounts/<any name>/user.session`, for
   example `accounts/old/`. When the server starts and the session connects, it moves under
   the user's identifier by itself, with any rules it had. The server refuses to start while
   a session is still where v0 kept it.
3. Start v1 with `--public-url`, open `/accounts`, add the bot with its token, and mark the
   same chats for the account and the bot again. Access starts empty.

## Running it

Long-lived over HTTP, one process for every client on the machine:

```sh
mcp-telegram \
  --address=127.0.0.1:8815 \
  --session-dir ~/.local/share/mcp-telegram \
  --download-dir ~/Downloads/telegram \
  --public-url=http://127.0.0.1:8815
```

The server serves `/mcp` and the pages behind a bearer token and `/healthz` without one.
The port reaches Telegram with this server's rights, and on loopback any local process can
knock, so the token is not optional and the comparison is constant-time.

Behind a gateway that adds the bearer and behind Cloudflare Access, on a host of its own:

```sh
mcp-telegram \
  --address=0.0.0.0:8815 \
  --session-dir=/session \
  --public-url=https://tg.example.com \
  --access-team-domain=example.cloudflareaccess.com \
  --access-aud="$ACCESS_AUD" \
  --access-email=owner@example.com
```

The image is published to `ghcr.io/svesh87/mcp-telegram`, built for amd64 and arm64 from
one static binary in a `scratch` image: no shell inside, nothing to reach the sessions
with. It runs as uid 65532 by default; whoever mounts a session directory should override
that with their own identifier so the directory stays writable.

```sh
docker run --rm \
  -e TELEGRAM_API_ID -e TELEGRAM_API_HASH -e MCP_AUTH_TOKEN \
  --user "$(id -u):$(id -g)" \
  -v "$HOME/.local/share/mcp-telegram:/session" \
  -p 127.0.0.1:8815:8815 \
  ghcr.io/svesh87/mcp-telegram:latest \
  --address=0.0.0.0:8815 --session-dir=/session \
  --public-url=http://127.0.0.1:8815
```

## Building and gates

Go 1.26. No build tags, no code generation.

```sh
gofmt -l .
go vet ./...
go test ./... -coverprofile=coverage.out
```

The tests cover the access decisions and their file, the token check against a local key
server, the reconnection, the sign-in, the link parsing, the pages, the message
conversion, the pagination through gotd's own iterators, and the Bot API against a local
stand-in. Coverage is checked in CI against a floor of 80%, and the build fails below it.

## What this is built on

- [gotd/td](https://github.com/gotd/td) for MTProto.
- [mark3labs/mcp-go](https://github.com/mark3labs/mcp-go) for MCP over streamable HTTP.
- The Bot API is called directly over HTTP; it is a handful of methods and needs no
  library. The Cloudflare Access check is the standard library's RSA and SHA-256.
