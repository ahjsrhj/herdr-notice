package engine

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

var testBaseTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func ptr[T any](value T) *T {
	return &value
}

func testConfig() config.Config {
	cfg := config.DefaultConfig()
	cfg.MachineName = "devbox"
	return cfg
}

func immediateBlockedConfig() config.Config {
	cfg := testConfig()
	cfg.BlockedAuthConfirmationSeconds = 0
	return cfg
}

type fakeNotifier struct {
	mu    sync.Mutex
	notes []bark.Notification
	ch    chan bark.Notification
	err   error
}

func newFakeNotifier() *fakeNotifier {
	return &fakeNotifier{ch: make(chan bark.Notification, 128)}
}

func (f *fakeNotifier) Enqueue(n bark.Notification) error {
	f.mu.Lock()
	f.notes = append(f.notes, n)
	err := f.err
	f.mu.Unlock()
	select {
	case f.ch <- n:
	default:
	}
	return err
}

func (f *fakeNotifier) snapshot() []bark.Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bark.Notification(nil), f.notes...)
}

func (f *fakeNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.notes)
}

func (f *fakeNotifier) wait(t *testing.T, timeout time.Duration) bark.Notification {
	t.Helper()
	select {
	case n := <-f.ch:
		return n
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for notification; got %d", f.count())
		return bark.Notification{}
	}
}

type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	tickers []*fakeTicker
	timers  []*fakeTimer
	created chan *fakeTicker
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now, created: make(chan *fakeTicker, 8)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var due []*fakeTimer
	for _, timer := range c.timers {
		if !timer.stopped && !timer.fired && !timer.due.After(now) {
			timer.fired = true
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	for _, timer := range due {
		timer.fn()
	}
	return now
}

func (c *fakeClock) NewTicker(d time.Duration) Ticker {
	t := &fakeTicker{ch: make(chan time.Time, 16), interval: d}
	c.mu.Lock()
	c.tickers = append(c.tickers, t)
	c.mu.Unlock()
	select {
	case c.created <- t:
	default:
	}
	return t
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) Timer {
	if d < 0 {
		d = 0
	}
	c.mu.Lock()
	timer := &fakeTimer{
		clock: c,
		due:   c.now.Add(d),
		fn:    f,
	}
	c.timers = append(c.timers, timer)
	c.mu.Unlock()
	return timer
}

func (c *fakeClock) Tick() {
	now := c.Now()
	c.mu.Lock()
	tickers := append([]*fakeTicker(nil), c.tickers...)
	c.mu.Unlock()
	for _, ticker := range tickers {
		select {
		case ticker.ch <- now:
		default:
		}
	}
}

func (c *fakeClock) waitForTicker(t *testing.T) *fakeTicker {
	t.Helper()
	select {
	case ticker := <-c.created:
		return ticker
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ticker creation")
		return nil
	}
}

type fakeTicker struct {
	ch       chan time.Time
	interval time.Duration
	mu       sync.Mutex
	stopped  bool
}

func (t *fakeTicker) Chan() <-chan time.Time { return t.ch }

func (t *fakeTicker) Stop() {
	t.mu.Lock()
	t.stopped = true
	t.mu.Unlock()
}

type fakeTimer struct {
	clock   *fakeClock
	due     time.Time
	fn      func()
	stopped bool
	fired   bool
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.stopped || t.fired {
		return false
	}
	t.stopped = true
	return true
}

type testScreenReader struct {
	mu    sync.Mutex
	calls []string
	fn    func(context.Context, string) (string, error)
}

func (r *testScreenReader) ReadScreenSummary(ctx context.Context, terminal string) (string, error) {
	r.mu.Lock()
	r.calls = append(r.calls, terminal)
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, terminal)
	}
	return "", nil
}

func (r *testScreenReader) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func mustNewEngine(t *testing.T, cfg config.Config, opts Options) *Engine {
	t.Helper()
	if opts.Notifier == nil {
		opts.Notifier = newFakeNotifier()
	}
	if opts.Clock == nil {
		opts.Clock = newFakeClock(testBaseTime)
	}
	if opts.Logger == nil {
		opts.Logger = discardLogger()
	}
	if opts.Hostname == nil {
		opts.Hostname = func() (string, error) { return "test-host", nil }
	}
	opts.Config = cfg
	e, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return e
}

func mustHandle(t *testing.T, e *Engine, msg hc.StreamMessage) {
	t.Helper()
	if err := e.HandleMessage(context.Background(), msg); err != nil {
		t.Fatalf("HandleMessage(%s) error = %v", msg.Kind, err)
	}
}

func snapshotMessage(terminals ...hc.Terminal) hc.StreamMessage {
	return hc.StreamMessage{
		Kind:     hc.MessageSnapshot,
		Snapshot: &hc.Snapshot{Terminals: terminals},
	}
}

func missedMessage(terminals ...hc.Terminal) hc.StreamMessage {
	return hc.StreamMessage{
		Kind:     hc.MessageMissed,
		Snapshot: &hc.Snapshot{Terminals: terminals},
	}
}

func eventMessage(event hc.Event) hc.StreamMessage {
	return hc.StreamMessage{Kind: hc.MessageEvent, Event: &event}
}

func liveTerminal(address string) hc.Terminal {
	return hc.Terminal{
		Address: address,
		State:   "live",
		Labels:  map[string]string{},
	}
}

func mainWorkingTerminal(address string) hc.Terminal {
	terminal := liveTerminal(address)
	terminal.Reported = true
	terminal.Status = status("working")
	return terminal
}

func childWorkingTerminal(address string) hc.Terminal {
	terminal := mainWorkingTerminal(address)
	terminal.Parent = ptr("main-agent")
	return terminal
}

func status(state string) *hc.Status {
	return &hc.Status{State: state}
}

func statusWith(state, kind, title, msg string) *hc.Status {
	s := &hc.Status{State: state, Title: title, Msg: msg}
	if kind != "" {
		s.Kind = ptr(kind)
	}
	return s
}

func statusEvent(terminal string, st *hc.Status) hc.Event {
	return hc.Event{
		Type:     hc.EventStatus,
		Terminal: terminal,
		Data: hc.EventData{
			Status:    st,
			HasStatus: true,
			Reported:  ptr(true),
		},
	}
}

func clearStatusEvent(terminal string) hc.Event {
	return hc.Event{
		Type:     hc.EventStatus,
		Terminal: terminal,
		Data: hc.EventData{
			HasStatus: true,
			Reported:  ptr(true),
		},
	}
}

func titleEvent(terminal, title string) hc.Event {
	return hc.Event{
		Type:     hc.EventTitle,
		Terminal: terminal,
		Data:     hc.EventData{Title: title},
	}
}

func turnEvent(terminal string, turn uint64, state string) hc.Event {
	return hc.Event{
		Type:     hc.EventTurn,
		Terminal: terminal,
		Data:     hc.EventData{Turn: ptr(turn), State: ptr(state)},
	}
}

func labelsEvent(terminal string, labels map[string]string, record *hc.Terminal) hc.Event {
	return hc.Event{
		Type:     hc.EventLabels,
		Terminal: terminal,
		Data: hc.EventData{
			Labels: labels,
			Record: record,
		},
	}
}

func createdEvent(record hc.Terminal) hc.Event {
	return hc.Event{
		Type:     hc.EventCreated,
		Terminal: record.Address,
		Data:     hc.EventData{Terminal: &record},
	}
}

func restartedEvent(record hc.Terminal) hc.Event {
	return hc.Event{
		Type:     hc.EventRestarted,
		Terminal: record.Address,
		Data:     hc.EventData{Terminal: &record},
	}
}

func finishedEvent(terminal, reason string, exitCode *int) hc.Event {
	return hc.Event{
		Type:     hc.EventFinished,
		Terminal: terminal,
		Data: hc.EventData{
			Reason:   ptr(reason),
			ExitCode: exitCode,
		},
	}
}

func lostEvent(terminal, reason string) hc.Event {
	return hc.Event{
		Type:     hc.EventLost,
		Terminal: terminal,
		Data:     hc.EventData{Reason: ptr(reason)},
	}
}

func removedEvent(terminal string) hc.Event {
	return hc.Event{
		Type:     hc.EventRemoved,
		Terminal: terminal,
		Data:     hc.EventData{IsObject: true},
	}
}

func heartbeatMessage(seq uint64) hc.StreamMessage {
	return hc.StreamMessage{Kind: hc.MessageHeartbeat, HeartbeatSeq: seq}
}

type scriptedStream struct {
	messages []hc.StreamMessage
	after    func(ctx context.Context, emit func(hc.StreamMessage) error) error
}

func (s *scriptedStream) Run(ctx context.Context, emit func(hc.StreamMessage) error) error {
	for _, msg := range s.messages {
		if err := emit(msg); err != nil {
			return err
		}
	}
	if s.after != nil {
		return s.after(ctx, emit)
	}
	return nil
}

type blockingStream struct {
	before  []hc.StreamMessage
	started chan struct{}
}

func (s *blockingStream) Run(ctx context.Context, emit func(hc.StreamMessage) error) error {
	for _, msg := range s.before {
		if err := emit(msg); err != nil {
			return err
		}
	}
	if s.started != nil {
		close(s.started)
	}
	<-ctx.Done()
	return ctx.Err()
}

func findSnapshot(t *testing.T, snap Snapshot, address string) TerminalSnapshot {
	t.Helper()
	for _, terminal := range snap.Terminals {
		if terminal.Address == address {
			return terminal
		}
	}
	t.Fatalf("terminal %q not found in snapshot %+v", address, snap)
	return TerminalSnapshot{}
}
