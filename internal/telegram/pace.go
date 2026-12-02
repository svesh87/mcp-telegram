package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// A long read is hundreds of requests in a row, and Telegram answers a client that asks
// too fast with FLOOD_WAIT: wait this many seconds before asking again. An account that
// keeps asking anyway is one Telegram starts to distrust. So every account goes through a
// pacer, which does two things:
//
//   - the requests a read pages through (history, replies, search, topics, dialogs) are
//     spaced out, a few a second with a small burst, so a long read does not ask too fast
//     in the first place;
//   - a FLOOD_WAIT is waited out and the request asked again, as long as the waiting for
//     one request stays under a cap. Beyond it the request fails with FloodWaitError, so
//     the caller can stop and come back later rather than hold a tool call for minutes.

// Pacing of the paged reads, and the cap on waiting out one request.
const (
	pacedPerSecond = 3
	pacedBurst     = 3
	floodWaitCap   = 120 * time.Second
	floodJitter    = 500 * time.Millisecond
)

// FloodWaitError says Telegram asked to wait longer than this server waits for one
// request.
type FloodWaitError struct {
	Method string
	Wait   time.Duration
}

func (e *FloodWaitError) Error() string {
	return fmt.Sprintf("Telegram asks to wait %d s before %s again: stop here and continue later",
		int(e.Wait.Seconds()), e.Method)
}

// pacer is the middleware of one account's connection.
type pacer struct {
	account string
	log     *slog.Logger

	rate   float64
	burst  float64
	cap    time.Duration
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) error
	jitter func() time.Duration

	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func newPacer(account string, log *slog.Logger) *pacer {
	return &pacer{
		account: account,
		log:     log,
		rate:    pacedPerSecond,
		burst:   pacedBurst,
		cap:     floodWaitCap,
		now:     time.Now,
		sleep:   sleepCtx,
		jitter:  func() time.Duration { return time.Duration(rand.Int64N(int64(floodJitter))) },
		tokens:  pacedBurst,
	}
}

// sleepCtx waits, or stops at once for a caller that gave up, even when there is nothing
// to wait for: a request nobody waits for any more is not sent.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// paged says whether a request is one a read pages through, or one a read makes on the
// side for every batch (the messages a batch quotes, a topic's title, the rest of a rich
// message that came in part), or one a feed list makes to see whether anything is new.
func paged(input bin.Encoder) bool {
	switch input.(type) {
	case *tg.MessagesGetHistoryRequest, *tg.MessagesGetRepliesRequest, *tg.MessagesSearchRequest,
		*tg.MessagesGetForumTopicsRequest, *tg.MessagesGetDialogsRequest, *tg.MessagesGetPeerDialogsRequest,
		*tg.MessagesGetMessagesRequest, *tg.ChannelsGetMessagesRequest, *tg.MessagesGetForumTopicsByIDRequest,
		*tg.MessagesGetRichMessageRequest:
		return true
	default:
		return false
	}
}

// methodOf names a request the way Telegram's documentation does, for the log.
func methodOf(input bin.Encoder) string {
	if named, ok := input.(interface{ TypeName() string }); ok {
		return named.TypeName()
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", input), "*tg.")
}

// turn waits for the request's turn: a token bucket that refills at the paced rate and
// holds a small burst. A token taken in advance is a wait owed, which keeps the order of
// requests that arrive together.
func (p *pacer) turn(ctx context.Context) error {
	p.mu.Lock()
	now := p.now()
	if !p.last.IsZero() {
		p.tokens = min(p.burst, p.tokens+now.Sub(p.last).Seconds()*p.rate)
	}
	p.last = now
	p.tokens--
	wait := time.Duration(0)
	if p.tokens < 0 {
		wait = time.Duration(-p.tokens / p.rate * float64(time.Second))
	}
	p.mu.Unlock()

	return p.sleep(ctx, wait)
}

// Handle implements telegram.Middleware.
func (p *pacer) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if paged(input) {
			if err := p.turn(ctx); err != nil {
				return err
			}
		}

		waited := time.Duration(0)
		for {
			err := next.Invoke(ctx, input, output)
			wait, ok := tgerr.AsFloodWait(err)
			if !ok {
				return err
			}

			method := methodOf(input)
			if waited+wait > p.cap {
				p.log.Warn("telegram flood wait over the cap", "account", p.account, "method", method,
					"seconds", int(wait.Seconds()))
				return &FloodWaitError{Method: method, Wait: wait}
			}

			p.log.Info("telegram flood wait", "account", p.account, "method", method, "seconds", int(wait.Seconds()))
			if err := p.sleep(ctx, wait+p.jitter()); err != nil {
				return err
			}
			waited += wait
		}
	}
}

// Incomplete says a read stopped before it was done and how to go on from where it
// stopped. It comes with the messages that were read.
type Incomplete struct {
	Reason string
	// NextOffsetID continues the read further back: pass it as offset_id.
	NextOffsetID int
	// NextMinID is the newest message read: pass it as min_id to read only what is newer.
	NextMinID int
}

func (e *Incomplete) Error() string { return "the read stopped early: " + e.Reason }
