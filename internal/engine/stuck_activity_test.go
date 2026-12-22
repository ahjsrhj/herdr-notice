package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
)

func TestStuckScreenActivityChangesDoNotNotify(t *testing.T) {
	cfg := testConfig()
	cfg.SubagentStuckTimeoutMinutes = 1
	cfg.StuckCooldownSeconds = 300
	clock := newFakeClock(testBaseTime)
	notifier := newFakeNotifier()

	var mu sync.Mutex
	call := 0
	screens := []string{"screen one", "screen two", "screen three", "screen four"}
	reader := &testScreenReader{fn: func(context.Context, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		value := screens[call]
		call++
		return value, nil
	}}
	engine := mustNewEngine(t, cfg, Options{
		Notifier:           notifier,
		Clock:              clock,
		ScreenReader:       reader,
		StuckCheckInterval: 15 * time.Second,
	})
	mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))

	clock.Advance(time.Minute)
	engine.CheckStuck(clock.Now())
	if got := notifier.count(); got != 0 {
		t.Fatalf("baseline notifications = %d, want 0", got)
	}
	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())
	if got := notifier.count(); got != 0 {
		t.Fatalf("changed-screen confirmation notifications = %d, want 0", got)
	}

	for cycle := 0; cycle < 2; cycle++ {
		clock.Advance(time.Minute)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 0 {
			t.Fatalf("cycle %d changed-screen notifications = %d, want 0", cycle, got)
		}
	}

	if got := len(reader.Calls()); got != 4 {
		t.Fatalf("screen reads = %d, want 4", got)
	}
	state := findSnapshot(t, engine.Snapshot(), "t1")
	if !state.LastActivityAt.Equal(clock.Now()) {
		t.Fatalf("last activity = %v, want %v", state.LastActivityAt, clock.Now())
	}
	if state.Stuck {
		t.Fatal("changing screen marked terminal as stuck")
	}
}

func newStuckProbeTestEngine(
	t *testing.T,
	reader *testScreenReader,
	logger *slog.Logger,
) (*Engine, *fakeNotifier, *fakeClock) {
	t.Helper()
	cfg := testConfig()
	cfg.SubagentStuckTimeoutMinutes = 1
	cfg.StuckCooldownSeconds = 300
	clock := newFakeClock(testBaseTime)
	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{
		Notifier:           notifier,
		Clock:              clock,
		ScreenReader:       reader,
		Logger:             logger,
		StuckCheckInterval: 15 * time.Second,
	})
	mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
	clock.Advance(time.Minute)
	engine.CheckStuck(clock.Now())
	if got := len(reader.Calls()); got != 1 {
		t.Fatalf("baseline screen reads = %d, want 1", got)
	}
	return engine, notifier, clock
}

func TestStuckScreenProbeRunsOutsideMutexAndCancelsOnIdle(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	var mu sync.Mutex
	call := 0
	reader := &testScreenReader{fn: func(ctx context.Context, _ string) (string, error) {
		mu.Lock()
		call++
		current := call
		mu.Unlock()
		if current == 1 {
			return "same screen", nil
		}
		close(started)
		select {
		case <-release:
			return "same screen", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}
	engine, notifier, clock := newStuckProbeTestEngine(t, reader, nil)
	clock.Advance(15 * time.Second)

	probeDone := make(chan struct{})
	go func() {
		engine.CheckStuck(clock.Now())
		close(probeDone)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("confirmation screen probe did not start")
	}

	eventDone := make(chan error, 1)
	go func() {
		eventDone <- engine.HandleMessage(
			context.Background(),
			eventMessage(statusEvent("t1", status("idle"))),
		)
	}()
	select {
	case err := <-eventDone:
		if err != nil {
			t.Fatalf("HandleMessage() error = %v", err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("HandleMessage blocked while screen probe was running")
	}

	close(release)
	select {
	case <-probeDone:
	case <-time.After(time.Second):
		t.Fatal("stuck probe did not finish after release")
	}
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications after idle transition = %d, want 0", got)
	}
	if state := findSnapshot(t, engine.Snapshot(), "t1"); state.Stuck ||
		state.CurrentStatus == nil || normalizeState(state.CurrentStatus.State) != "idle" {
		t.Fatalf("terminal after idle transition = %+v", state)
	}
}

func TestStuckScreenProbeCancelsOnNewHCEvent(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	var mu sync.Mutex
	call := 0
	reader := &testScreenReader{fn: func(ctx context.Context, _ string) (string, error) {
		mu.Lock()
		call++
		current := call
		mu.Unlock()
		if current == 1 {
			return "same screen", nil
		}
		close(started)
		select {
		case <-release:
			return "same screen", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}
	engine, notifier, clock := newStuckProbeTestEngine(t, reader, nil)
	clock.Advance(15 * time.Second)

	probeDone := make(chan struct{})
	go func() {
		engine.CheckStuck(clock.Now())
		close(probeDone)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("confirmation screen probe did not start")
	}

	eventTime := clock.Now()
	mustHandle(t, engine, eventMessage(titleEvent("t1", "new work")))
	close(release)
	select {
	case <-probeDone:
	case <-time.After(time.Second):
		t.Fatal("stuck probe did not finish after release")
	}

	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications after new hc event = %d, want 0", got)
	}
	state := findSnapshot(t, engine.Snapshot(), "t1")
	if !state.LastActivityAt.Equal(eventTime) {
		t.Fatalf("last activity = %v, want event time %v", state.LastActivityAt, eventTime)
	}
}

func TestStuckScreenProbeNotFoundCancelsAndSuppressesPolling(t *testing.T) {
	var mu sync.Mutex
	call := 0
	reader := &testScreenReader{fn: func(context.Context, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		call++
		if call == 2 {
			return "", hc.ErrTerminalNotFound
		}
		return "same screen", nil
	}}
	engine, notifier, clock := newStuckProbeTestEngine(t, reader, nil)
	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())
	if got := notifier.count(); got != 0 {
		t.Fatalf("not_found notifications = %d, want 0", got)
	}
	if got := len(reader.Calls()); got != 2 {
		t.Fatalf("screen reads after not_found = %d, want 2", got)
	}

	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())
	if got := len(reader.Calls()); got != 2 {
		t.Fatalf("screen reads while terminal is unavailable = %d, want 2", got)
	}

	mustHandle(t, engine, eventMessage(titleEvent("t1", "terminal returned")))
	clock.Advance(time.Minute)
	engine.CheckStuck(clock.Now())
	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())
	if got := notifier.count(); got != 1 {
		t.Fatalf("notifications after terminal recovery and confirmation = %d, want 1", got)
	}
}

func TestStuckScreenProbeTransientErrorDelaysNotification(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var mu sync.Mutex
	call := 0
	reader := &testScreenReader{fn: func(context.Context, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		call++
		if call == 2 {
			return "", errors.New("temporary hc read failure")
		}
		return "same screen", nil
	}}
	engine, notifier, clock := newStuckProbeTestEngine(t, reader, logger)
	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications after transient error = %d, want 0", got)
	}
	if !strings.Contains(logBuf.String(), "stuck screen probe failed") {
		t.Fatalf("transient error was not logged:\n%s", logBuf.String())
	}

	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications after one recovery probe = %d, want 0", got)
	}
	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())
	if got := notifier.count(); got != 1 {
		t.Fatalf("notifications after two stable probes = %d, want 1", got)
	}
}

func TestStuckBodyDoesNotDuplicateSubtitle(t *testing.T) {
	cfg := testConfig()
	cfg.SubagentStuckTimeoutMinutes = 1
	clock := newFakeClock(testBaseTime)
	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{
		Notifier:           notifier,
		Clock:              clock,
		ScreenReader:       &testScreenReader{},
		StuckCheckInterval: 15 * time.Second,
	})

	terminal := childWorkingTerminal("t1")
	terminal.Cwd = "/work/project-alpha"
	terminal.Status = statusWith("working", "", "Figma Design Research And Analysis", "")
	mustHandle(t, engine, snapshotMessage(terminal))
	clock.Advance(time.Minute)
	engine.CheckStuck(clock.Now())
	clock.Advance(15 * time.Second)
	engine.CheckStuck(clock.Now())

	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("stuck notifications = %d, want 1", len(notes))
	}
	n := notes[0]
	if !strings.Contains(n.Subtitle, "Figma Design Research And Analysis") {
		t.Fatalf("subtitle = %q, want status title", n.Subtitle)
	}
	if n.Body == "Figma Design Research And Analysis" {
		t.Fatalf("body duplicates subtitle title: %q", n.Body)
	}
	if !strings.Contains(n.Body, "1 分钟") || !strings.Contains(n.Body, "没有新活动") {
		t.Fatalf("stuck body = %q, want timeout explanation", n.Body)
	}
}

func TestNotificationBodyDeduplicationAcrossKinds(t *testing.T) {
	engine := mustNewEngine(t, testConfig(), Options{
		ScreenReader: &testScreenReader{},
		Clock:        newFakeClock(testBaseTime),
	})
	terminal := &trackedTerminal{
		key:            "t1",
		machine:        "devbox",
		role:           RoleMain,
		lastActivityAt: testBaseTime,
	}

	doneFallback := "工作已完成，详情请在 herdr 中查看。"
	errorFallback := "Agent 报告了错误，详情请在 herdr 中查看。"
	blockedFallback := "需要处理阻塞状态，详情请在 herdr 中查看。"
	tests := []struct {
		name     string
		kind     notificationKind
		status   *hc.Status
		fallback string
		wantBody string
	}{
		{
			name:     "main done",
			kind:     kindMainDone,
			status:   statusWith("done", "", "Build complete", ""),
			fallback: doneFallback,
			wantBody: doneFallback,
		},
		{
			name:     "error",
			kind:     kindError,
			status:   statusWith("error", "", "Build failed", ""),
			fallback: errorFallback,
			wantBody: errorFallback,
		},
		{
			name:     "blocked title without kind",
			kind:     kindBlocked,
			status:   statusWith("blocked", "", "Waiting for input", ""),
			fallback: blockedFallback,
			wantBody: blockedFallback,
		},
		{
			name:     "blocked kind remains informative",
			kind:     kindBlocked,
			status:   statusWith("blocked", "permission", "Allow access", ""),
			fallback: blockedFallback,
			wantBody: "Allow access",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := engine.buildCandidate(
				terminal,
				test.kind,
				test.status,
				test.fallback,
				"audit-test",
			)
			if candidate.notification.Body != test.wantBody {
				t.Fatalf("body = %q, want %q", candidate.notification.Body, test.wantBody)
			}
		})
	}
}

func TestNotificationDispatchAudit(t *testing.T) {
	tests := []struct {
		name       string
		notifier   func() *fakeNotifier
		wantResult string
	}{
		{
			name:       "enqueued",
			notifier:   newFakeNotifier,
			wantResult: "enqueued",
		},
		{
			name: "failed",
			notifier: func() *fakeNotifier {
				notifier := newFakeNotifier()
				notifier.err = errors.New("queue unavailable")
				return notifier
			},
			wantResult: "failed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
			cfg := testConfig()
			cfg.SubagentStuckTimeoutMinutes = 1
			cfg.Bark.Endpoints = []config.BarkEndpoint{{
				Name:      "primary",
				Server:    "https://bark.example.invalid/private-path",
				DeviceKey: "fixture-value-123",
				Enabled:   true,
			}}
			clock := newFakeClock(testBaseTime)
			notifier := test.notifier()
			engine := mustNewEngine(t, cfg, Options{
				Notifier:           notifier,
				Clock:              clock,
				ScreenReader:       &testScreenReader{},
				Logger:             logger,
				StuckCheckInterval: 15 * time.Second,
			})
			mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
			clock.Advance(time.Minute)
			engine.CheckStuck(clock.Now())
			clock.Advance(15 * time.Second)
			engine.CheckStuck(clock.Now())

			output := logBuf.String()
			for _, want := range []string{
				"notification dispatch audit",
				"terminal=t1",
				"kind=stuck",
				"state=working",
				"silent_age=1m15s",
				"last_activity_age=1m15s",
				"trigger_reason=screen_unchanged_after_confirmation",
				"result=" + test.wantResult,
			} {
				if !strings.Contains(output, want) {
					t.Fatalf("audit log missing %q:\n%s", want, output)
				}
			}
			if strings.Contains(output, "fixture-value-123") ||
				strings.Contains(output, "https://bark.example.invalid/private-path") {
				t.Fatalf("audit log leaked Bark credentials or URL:\n%s", output)
			}
		})
	}
}
