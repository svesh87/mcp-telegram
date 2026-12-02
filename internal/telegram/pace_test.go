package telegram

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// floodInvoker refuses with FLOOD_WAIT a set number of times, then answers.
type floodInvoker struct {
	mu     sync.Mutex
	floods []int
	calls  int
}

func (f *floodInvoker) Invoke(context.Context, bin.Encoder, bin.Decoder) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.floods) > 0 {
		seconds := f.floods[0]
		f.floods = f.floods[1:]
		return tgerr.New(420, "FLOOD_WAIT_"+itoa(seconds))
	}
	return nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}

// testPacer sleeps on a clock it moves itself, and records every sleep.
func testPacer(log *bytes.Buffer) (*pacer, *[]time.Duration) {
	var slept []time.Duration
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	p := newPacer("100200300", slog.New(slog.NewTextHandler(log, nil)))
	p.now = func() time.Time { return clock }
	p.jitter = func() time.Duration { return 0 }
	p.sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if d > 0 {
			slept = append(slept, d)
			clock = clock.Add(d)
		}
		return nil
	}
	return p, &slept
}

// A FLOOD_WAIT is waited out and the request asked again, with one line in the log per
// wait: who, which method, how long. Nothing of what was asked.
func TestFloodWaitIsWaitedOut(t *testing.T) {
	var log bytes.Buffer
	p, slept := testPacer(&log)
	next := &floodInvoker{floods: []int{3, 5}}

	err := p.Handle(next).Invoke(context.Background(), &tg.MessagesGetHistoryRequest{}, nil)
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if next.calls != 3 {
		t.Errorf("the request was asked %d times", next.calls)
	}
	if len(*slept) != 2 || (*slept)[0] != 3*time.Second || (*slept)[1] != 5*time.Second {
		t.Errorf("the waits were %v", *slept)
	}
	if strings.Count(log.String(), "telegram flood wait") != 2 || !strings.Contains(log.String(), "messages.getHistory") ||
		!strings.Contains(log.String(), "account=100200300") || !strings.Contains(log.String(), "seconds=3") {
		t.Errorf("the log: %s", log.String())
	}
}

// Beyond the cap the request fails with a reason that says how long Telegram wants.
func TestFloodWaitOverTheCap(t *testing.T) {
	var log bytes.Buffer
	p, slept := testPacer(&log)
	next := &floodInvoker{floods: []int{100, 30}}

	err := p.Handle(next).Invoke(context.Background(), &tg.MessagesGetRepliesRequest{}, nil)
	var flood *FloodWaitError
	if !errors.As(err, &flood) || flood.Wait != 30*time.Second || !strings.Contains(err.Error(), "wait 30 s") {
		t.Fatalf("Invoke = %v", err)
	}
	if len(*slept) != 1 {
		t.Errorf("the waits were %v", *slept)
	}
	if !strings.Contains(log.String(), "over the cap") {
		t.Errorf("the log: %s", log.String())
	}

	// A premium flood wait is a flood wait too.
	next = &floodInvoker{}
	premium := p.Handle(InvokerFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
		next.calls++
		return tgerr.New(420, "FLOOD_PREMIUM_WAIT_600")
	}))
	if err := premium.Invoke(context.Background(), &tg.MessagesSearchRequest{}, nil); !errors.As(err, &flood) {
		t.Errorf("a premium flood wait: %v", err)
	}

	// Other failures pass through as they are.
	other := p.Handle(InvokerFunc(func(context.Context, bin.Encoder, bin.Decoder) error { return errDown }))
	if err := other.Invoke(context.Background(), &tg.AuthLogOutRequest{}, nil); !errors.Is(err, errDown) {
		t.Errorf("another failure: %v", err)
	}
}

// A caller that gives up while the pacer waits is let go at once.
func TestFloodWaitStopsWithTheContext(t *testing.T) {
	p := newPacer("1", slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	p.jitter = func() time.Duration { return 0 }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := p.Handle(&floodInvoker{floods: []int{5}}).Invoke(ctx, &tg.AuthLogOutRequest{}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Invoke = %v", err)
	}
	if err := p.Handle(&floodInvoker{}).Invoke(ctx, &tg.MessagesGetHistoryRequest{}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a paced request with a cancelled context = %v", err)
	}
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepCtx = %v", err)
	}
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Errorf("sleepCtx = %v", err)
	}
}

// The paged reads are spaced out: a burst goes at once, the rest at the paced rate. Other
// requests are not held.
func TestPagedReadsArePaced(t *testing.T) {
	var log bytes.Buffer
	p, slept := testPacer(&log)
	invoke := p.Handle(&floodInvoker{})

	for i := 0; i < pacedBurst+3; i++ {
		if err := invoke.Invoke(context.Background(), &tg.MessagesGetHistoryRequest{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(*slept) != 3 {
		t.Fatalf("the waits were %v", *slept)
	}
	for _, wait := range *slept {
		if wait < 300*time.Millisecond || wait > 340*time.Millisecond {
			t.Errorf("a wait of %v, want about a third of a second", wait)
		}
	}

	before := len(*slept)
	for i := 0; i < 10; i++ {
		_ = invoke.Invoke(context.Background(), &tg.MessagesSendMessageRequest{}, nil)
	}
	if len(*slept) != before {
		t.Error("a request that is not a paged read was held")
	}

	for _, input := range []bin.Encoder{&tg.MessagesGetRepliesRequest{}, &tg.MessagesSearchRequest{},
		&tg.MessagesGetForumTopicsRequest{}, &tg.MessagesGetDialogsRequest{}, &tg.MessagesGetPeerDialogsRequest{}} {
		if !paged(input) {
			t.Errorf("%T is not paced", input)
		}
	}
	if methodOf(fakeEncoder{}) != "telegram.fakeEncoder" {
		t.Errorf("a request without a type name is called %q", methodOf(fakeEncoder{}))
	}
}

type fakeEncoder struct{}

func (fakeEncoder) Encode(*bin.Buffer) error { return nil }

// InvokerFunc is a tg.Invoker made of a function, for these tests.
type InvokerFunc func(ctx context.Context, input bin.Encoder, output bin.Decoder) error

func (f InvokerFunc) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	return f(ctx, input, output)
}

// A history Telegram cut short hands over what was read, with where to go on from.
func TestHistoryCutShortByAFloodWait(t *testing.T) {
	january := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	full := make([]tg.MessageClass, 0, historyBatch)
	for i := 0; i < historyBatch; i++ {
		full = append(full, chatMessage(500-i, january, "m"))
	}

	// A second page stands behind the first, so the history is not over when the wait comes.
	invoker := &fakeInvoker{t: t, pages: [][]tg.MessageClass{full, {chatMessage(1, january, "older")}}}
	floodAfterFirst := InvokerFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if len(invoker.historyOffsets) >= 1 {
			return &FloodWaitError{Method: "messages.getHistory", Wait: 300 * time.Second}
		}
		return invoker.Invoke(ctx, input, output)
	})

	client := wired(t, invoker)
	client.raw = tg.NewClient(floodAfterFirst)

	messages, err := client.History(context.Background(), ChannelChatID(1111111111), HistoryOptions{})
	var incomplete *Incomplete
	if !errors.As(err, &incomplete) {
		t.Fatalf("History = %v", err)
	}
	if len(messages) != historyBatch || incomplete.NextOffsetID != 401 || incomplete.NextMinID != 500 ||
		!strings.Contains(incomplete.Error(), "wait 300 s") {
		t.Errorf("%d messages, %+v", len(messages), incomplete)
	}

	// With nothing read there is nothing to hand over, only the reason.
	invoker.historyOffsets = []int{0}
	_, err = client.History(context.Background(), ChannelChatID(1111111111), HistoryOptions{})
	var flood *FloodWaitError
	if !errors.As(err, &flood) || errors.As(err, &incomplete) {
		t.Errorf("a read that got nothing: %v", err)
	}
}
