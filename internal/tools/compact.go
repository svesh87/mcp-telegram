package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/svesh87/mcp-telegram/internal/telegram"
)

// A batch of a few hundred messages in the full shape is a hundred kilobytes, and some
// clients keep a tool answer that large in a file and show the model only its start. The
// compact shape carries what reading needs and nothing else: short keys, a minute-precise
// date, the author's name, the text, what it answers, what is attached and what could not
// be read. Identifiers of
// authors, usernames, edit dates and per-message links are left out; the link of any
// message can be built from link_base and its id.

// Output formats.
const (
	formatFull    = "full"
	formatCompact = "compact"
)

// maxBatchBytes caps what one feed read answers with, whatever its limit: a batch that
// does not fit stops early and says there is more. Kept well under the size at which an agent
// client stops showing a tool result inline (Claude Code moved a 107 KB answer to a file).
const maxBatchBytes = 40 << 10

// minBatchBytes is the least a caller may ask a batch to fit in.
const minBatchBytes = 1 << 10

const maxBytesHelp = "How big the whole answer may get, in bytes, 1024 to 40960: for a client whose " +
	"tool output is cut shorter. What does not fit is left for the next read."

// authorWidth caps an author's name in the compact shape.
const authorWidth = 24

const formatHelp = "\"compact\" for short keys (i id, d date MM-DDTHH:MM UTC, a author, t text, r reply to, " +
	"rq the start of the replied message when it is not in the same answer, th thread when it differs from the " +
	"one read, att attachments, u hidden links, s service, nr the reason something of the message was not read), " +
	"with link_base and link_thread at the top to build links; \"full\" for every field."

// Quoting: the start of a replied message that is not in the batch, so an answer whose
// question came in an earlier batch still reads. At most this many are looked up per
// batch, in one request.
const (
	quoteLength = 150
	maxQuotes   = 50
)

// compactMessage is one message in the compact shape.
type compactMessage struct {
	I   int      `json:"i"`
	D   string   `json:"d"`
	A   string   `json:"a,omitempty"`
	T   string   `json:"t,omitempty"`
	R   int      `json:"r,omitempty"`
	Rq  string   `json:"rq,omitempty"`
	Th  int      `json:"th,omitempty"`
	Att []string `json:"att,omitempty"`
	U   []string `json:"u,omitempty"`
	S   string   `json:"s,omitempty"`
	Nr  string   `json:"nr,omitempty"`
}

func formatArg(req mcp.CallToolRequest, fallback string) (string, error) {
	format := strings.TrimSpace(req.GetString("format", fallback))
	if format != formatFull && format != formatCompact {
		return "", fmt.Errorf("format %q is not one: use %q or %q", format, formatCompact, formatFull)
	}
	return format, nil
}

// compact turns a message into the compact shape. The thread being read is left out of
// each message, since it is the same for all of them.
func compact(message telegram.Message, thread int) compactMessage {
	out := compactMessage{I: message.ID, D: message.Date.UTC().Format("01-02T15:04")}
	if message.Service != "" {
		out.S = message.Service
		return out
	}

	name := []rune(strings.TrimSpace(message.Author.Name))
	if len(name) > authorWidth {
		name = append(name[:authorWidth-1], '…')
	}
	out.A, out.T, out.R = string(name), message.Text, message.ReplyToMessageID
	out.Nr = message.NotReadReason
	if message.ThreadID != thread {
		out.Th = message.ThreadID
	}
	for _, attachment := range message.Attachments {
		out.Att = append(out.Att, compactAttachment(attachment))
	}
	for _, link := range message.Links {
		out.U = append(out.U, link.URL)
	}
	return out
}

// compactAttachment says what is attached in a few words: "photo 1280x960",
// "doc statement.pdf 1.2MB", "voice 7s".
func compactAttachment(attachment telegram.Attachment) string {
	words := []string{attachment.Kind}
	if attachment.Kind == telegram.KindDocument {
		words[0] = "doc"
	}
	if attachment.FileName != "" {
		words = append(words, attachment.FileName)
	}
	if attachment.Width > 0 && attachment.Height > 0 {
		words = append(words, fmt.Sprintf("%dx%d", attachment.Width, attachment.Height))
	}
	if attachment.Duration > 0 {
		words = append(words, fmt.Sprintf("%.0fs", attachment.Duration))
	}
	if attachment.Size > 0 && attachment.Kind != telegram.KindPhoto {
		words = append(words, humanSize(attachment.Size))
	}
	return strings.Join(words, " ")
}

func humanSize(size int64) string {
	switch {
	case size >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(size)/(1<<20))
	case size >= 1<<10:
		return fmt.Sprintf("%dKB", size>>10)
	default:
		return fmt.Sprintf("%dB", size)
	}
}

// linkBase reads the part of the messages' links before the message id, and the thread
// they carry, so a caller can build any message's link from its id.
func linkBase(messages []telegram.Message) (string, int) {
	for _, message := range messages {
		if message.Link == "" {
			continue
		}
		link, query, _ := strings.Cut(message.Link, "?")
		cut := strings.LastIndex(link, "/")
		if cut < 0 {
			continue
		}
		thread := 0
		if value, ok := strings.CutPrefix(query, "thread="); ok {
			_, _ = fmt.Sscanf(value, "%d", &thread)
		}
		return link[:cut+1], thread
	}
	return "", 0
}

// shaped turns messages into the chosen shape, keeping as many as fit in limit bytes when
// a limit is given (at least one, so a read always moves on), and answers how many it kept.
func shaped(messages []telegram.Message, format string, thread, limit int, quotes map[int]string) (any, int) {
	if format == formatFull {
		if limit <= 0 {
			if messages == nil {
				messages = []telegram.Message{}
			}
			return messages, len(messages)
		}
		kept := fitting(len(messages), limit, func(i int) any { return messages[i] })
		return messages[:kept], kept
	}

	out := make([]compactMessage, 0, len(messages))
	for _, message := range messages {
		short := compact(message, thread)
		short.Rq = quotes[short.R]
		out = append(out, short)
	}
	if limit <= 0 {
		return out, len(out)
	}
	kept := fitting(len(out), limit, func(i int) any { return out[i] })
	return out[:kept], kept
}

// quotes looks up, in one request, the messages that messages of a batch answer but that
// are not in the batch, and answers the start of each. A reply's question comes before it,
// so whatever the batch is cut to later, a reply that stays has its question either in the
// batch or among these. A lookup that fails costs only the quotes.
func quotes(ctx context.Context, client Account, chatID int64, messages []telegram.Message) map[int]string {
	in := map[int]bool{}
	for _, message := range messages {
		in[message.ID] = true
	}

	var missing []int
	asked := map[int]bool{}
	for _, message := range messages {
		id := message.ReplyToMessageID
		if id == 0 || in[id] || asked[id] || len(missing) == maxQuotes {
			continue
		}
		asked[id] = true
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return nil
	}

	found, err := client.MessagesByID(ctx, chatID, missing)
	if err != nil {
		return nil
	}

	out := map[int]string{}
	for _, message := range found {
		text := []rune(strings.TrimSpace(message.Text))
		switch {
		case len(text) > quoteLength:
			out[message.ID] = string(text[:quoteLength-1]) + "…"
		case len(text) > 0:
			out[message.ID] = string(text)
		case message.Service != "":
			out[message.ID] = "[" + message.Service + "]"
		case len(message.Attachments) > 0:
			out[message.ID] = "[" + compactAttachment(message.Attachments[0]) + "]"
		}
	}
	return out
}

// maxBytesArg reads max_bytes: how big the messages of one answer may get. A client with a
// small limit on tool output asks for less; fallback applies when it does not ask, and zero
// means no cap.
func maxBytesArg(req mcp.CallToolRequest, fallback int) (int, error) {
	limit := req.GetInt("max_bytes", fallback)
	if limit == 0 && fallback == 0 {
		return 0, nil
	}
	if limit < minBatchBytes || limit > maxBatchBytes {
		return 0, fmt.Errorf("max_bytes must be between %d and %d", minBatchBytes, maxBatchBytes)
	}
	return limit, nil
}

// defaultCap is the size cap of an answer that did not ask for one: the compact shape is
// for clients with little room, the full one keeps its old way of answering everything.
func defaultCap(format string) int {
	if format == formatCompact {
		return maxBatchBytes
	}
	return 0
}

// trimmed shapes messages within limit bytes, keeping the oldest when the read went forward
// and the newest when it went back from the newest message, and answers the messages kept.
func trimmed(messages []telegram.Message, format string, thread, limit int, quoted map[int]string, keepNewest bool) (any, []telegram.Message) {
	if limit <= 0 || !keepNewest {
		shape, kept := shaped(messages, format, thread, limit, quoted)
		return shape, messages[:kept]
	}

	// From the newest back: the latest messages are what a read of the latest asked for.
	reversed := make([]telegram.Message, len(messages))
	for i, message := range messages {
		reversed[len(messages)-1-i] = message
	}
	_, kept := shaped(reversed, format, thread, limit, quoted)
	tail := messages[len(messages)-kept:]
	shape, _ := shaped(tail, format, thread, 0, quoted)
	return shape, tail
}

// fitting counts how many of the first items fit in limit bytes once encoded.
func fitting(count, limit int, item func(int) any) int {
	total := 0
	for i := 0; i < count; i++ {
		raw, err := json.Marshal(item(i))
		if err != nil {
			return i
		}
		total += len(raw) + 1
		if total > limit && i > 0 {
			return i
		}
	}
	return count
}

// envelopeSlack covers the fields of an answer that are only known once the messages are
// cut: the count, the ids to go on from, link_base and link_thread, trimmed.
const envelopeSlack = 160

// room answers how many bytes the messages of an answer may take so that the whole answer,
// envelope included, stays within limit. envelope is the answer with no messages yet. Zero
// limit stays zero (no cap); otherwise at least one byte is left, so a batch still keeps
// its first message and a read always moves on.
func room(limit int, envelope any) int {
	if limit <= 0 {
		return 0
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return limit
	}
	return max(limit-len(raw)-envelopeSlack, 1)
}
