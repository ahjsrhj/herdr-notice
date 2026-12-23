package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

func TestSubagentStuckFallback(t *testing.T) {
	t.Run("baseline then unchanged confirmation triggers and respects cooldown", func(t *testing.T) {
		cfg := testConfig()
		cfg.SubagentStuckTimeoutMinutes = 10
		cfg.StuckCooldownSeconds = 300
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		reader := &testScreenReader{}
		engine := mustNewEngine(t, cfg, Options{
			Notifier:     notifier,
			Clock:        clock,
			ScreenReader: reader,
		})

		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		clock.Advance(9*time.Minute + 59*time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 0 {
			t.Fatalf("early stuck notifications = %d, want 0", got)
		}
		if calls := reader.Calls(); len(calls) != 0 {
			t.Fatalf("screen reads before timeout = %v, want none", calls)
		}

		clock.Advance(time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 0 {
			t.Fatalf("baseline probe notifications = %d, want 0", got)
		}
		if calls := reader.Calls(); len(calls) != 1 {
			t.Fatalf("baseline screen reads = %v, want 1", calls)
		}

		clock.Advance(14 * time.Second)
		engine.CheckStuck(clock.Now())
		if calls := reader.Calls(); len(calls) != 1 {
			t.Fatalf("screen reads before confirmation interval = %v, want 1", calls)
		}

		clock.Advance(time.Second)
		engine.CheckStuck(clock.Now())
		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("stuck notifications = %d, want 1", len(notes))
		}
		if !strings.Contains(notes[0].Title, "可能卡住") || notes[0].Level != bark.LevelTimeSensitive {
			t.Fatalf("stuck notification = %+v", notes[0])
		}
		if !strings.Contains(notes[0].Body, "10 分钟") {
			t.Fatalf("stuck body = %q, want timeout text", notes[0].Body)
		}
		if !findSnapshot(t, engine.Snapshot(), "t1").Stuck {
			t.Fatal("snapshot did not mark terminal as stuck")
		}

		clock.Advance(4*time.Minute + 59*time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 1 {
			t.Fatalf("stuck notification inside cooldown = %d, want 1", got)
		}
		if calls := reader.Calls(); len(calls) != 2 {
			t.Fatalf("screen reads inside cooldown = %v, want 2", calls)
		}

		clock.Advance(time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 2 {
			t.Fatalf("stuck reminder after cooldown = %d, want 2", got)
		}
		if calls := reader.Calls(); len(calls) != 3 {
			t.Fatalf("screen reads after cooldown = %v, want 3", calls)
		}
	})

	t.Run("heartbeats do not refresh activity", func(t *testing.T) {
		cfg := testConfig()
		cfg.SubagentStuckTimeoutMinutes = 10
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{
			Notifier:     notifier,
			Clock:        clock,
			ScreenReader: &testScreenReader{},
		})

		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		clock.Advance(5 * time.Minute)
		mustHandle(t, engine, heartbeatMessage(1))
		clock.Advance(4 * time.Minute)
		mustHandle(t, engine, heartbeatMessage(2))
		mustHandle(t, engine, eventMessage(hc.Event{Type: "future_fact", Terminal: "t1"}))
		clock.Advance(time.Minute)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 0 {
			t.Fatalf("baseline probe notifications = %d, want 0", got)
		}
		clock.Advance(15 * time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 1 {
			t.Fatalf("heartbeat-reset stuck notifications = %d, want 1", got)
		}
	})

	t.Run("activity resets timeout", func(t *testing.T) {
		cfg := testConfig()
		cfg.SubagentStuckTimeoutMinutes = 10
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{
			Notifier:     notifier,
			Clock:        clock,
			ScreenReader: &testScreenReader{},
		})

		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		clock.Advance(6 * time.Minute)
		mustHandle(t, engine, eventMessage(titleEvent("t1", "still alive")))
		clock.Advance(4 * time.Minute)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 0 {
			t.Fatalf("stuck after activity reset = %d, want 0", got)
		}
		clock.Advance(6 * time.Minute)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 0 {
			t.Fatalf("baseline probe notifications = %d, want 0", got)
		}
		clock.Advance(15 * time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 1 {
			t.Fatalf("stuck after fresh timeout = %d, want 1", got)
		}
	})

	t.Run("non working and cleared states are excluded", func(t *testing.T) {
		states := []string{"idle", "done", "blocked", "error"}
		for _, state := range states {
			t.Run(state, func(t *testing.T) {
				cfg := immediateBlockedConfig()
				cfg.SubagentStuckTimeoutMinutes = 1
				notifier := newFakeNotifier()
				clock := newFakeClock(testBaseTime)
				reader := &testScreenReader{}
				engine := mustNewEngine(t, cfg, Options{
					Notifier:     notifier,
					Clock:        clock,
					ScreenReader: reader,
				})

				mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
				mustHandle(t, engine, eventMessage(statusEvent("t1", status(state))))
				before := notifier.count()
				clock.Advance(10 * time.Minute)
				engine.CheckStuck(clock.Now())
				if got := notifier.count(); got != before {
					t.Fatalf("state %s produced stuck notification: %d -> %d", state, before, got)
				}
				if calls := reader.Calls(); len(calls) != 0 {
					t.Fatalf("state %s screen reads = %v, want none", state, calls)
				}
			})
		}

		t.Run("current status cleared with stale last status", func(t *testing.T) {
			cfg := testConfig()
			cfg.SubagentStuckTimeoutMinutes = 1
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			reader := &testScreenReader{}
			engine := mustNewEngine(t, cfg, Options{
				Notifier:     notifier,
				Clock:        clock,
				ScreenReader: reader,
			})

			mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
			mustHandle(t, engine, eventMessage(clearStatusEvent("t1")))
			clock.Advance(10 * time.Minute)
			engine.CheckStuck(clock.Now())
			if got := notifier.count(); got != 0 {
				t.Fatalf("cleared current status produced %d notifications, want 0", got)
			}
			if calls := reader.Calls(); len(calls) != 0 {
				t.Fatalf("cleared current status screen reads = %v, want none", calls)
			}
		})
	})

	t.Run("role policy and termination filtering", func(t *testing.T) {
		cases := []struct {
			name      string
			terminal  func() (terminal hc.Terminal, after func(*Engine, *fakeClock))
			wantNotes int
		}{
			{
				name:      "main agent",
				terminal:  func() (hc.Terminal, func(*Engine, *fakeClock)) { return mainWorkingTerminal("t1"), nil },
				wantNotes: 0,
			},
			{
				name: "muted child",
				terminal: func() (hc.Terminal, func(*Engine, *fakeClock)) {
					t := childWorkingTerminal("t1")
					t.Labels[LabelNotice] = "mute"
					return t, nil
				},
				wantNotes: 0,
			},
			{
				name: "stuck-only child",
				terminal: func() (hc.Terminal, func(*Engine, *fakeClock)) {
					t := childWorkingTerminal("t1")
					t.Labels[LabelNotice] = "stuck-only"
					return t, nil
				},
				wantNotes: 1,
			},
			{
				name: "all child",
				terminal: func() (hc.Terminal, func(*Engine, *fakeClock)) {
					t := childWorkingTerminal("t1")
					t.Labels[LabelNotice] = "all"
					return t, nil
				},
				wantNotes: 1,
			},
			{
				name: "terminated child",
				terminal: func() (hc.Terminal, func(*Engine, *fakeClock)) {
					return childWorkingTerminal("t1"), func(e *Engine, _ *fakeClock) {
						mustHandleForTest(e, eventMessage(lostEvent("t1", "holder_lost")))
					}
				},
				wantNotes: 1, // the lost notification itself
			},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				cfg := testConfig()
				cfg.SubagentStuckTimeoutMinutes = 1
				notifier := newFakeNotifier()
				clock := newFakeClock(testBaseTime)
				engine := mustNewEngine(t, cfg, Options{
					Notifier:     notifier,
					Clock:        clock,
					ScreenReader: &testScreenReader{},
				})

				terminal, after := test.terminal()
				mustHandle(t, engine, snapshotMessage(terminal))
				if after != nil {
					after(engine, clock)
				}
				before := notifier.count()
				clock.Advance(5 * time.Minute)
				engine.CheckStuck(clock.Now())
				clock.Advance(15 * time.Second)
				engine.CheckStuck(clock.Now())
				if got := notifier.count(); got != test.wantNotes {
					t.Fatalf("notifications after stuck check = %d, want %d (before %d)", got, test.wantNotes, before)
				}
			})
		}
	})

	t.Run("snapshot resets activity and preserves cooldown", func(t *testing.T) {
		cfg := testConfig()
		cfg.SubagentStuckTimeoutMinutes = 1
		cfg.StuckCooldownSeconds = 600
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		reader := &testScreenReader{}
		engine := mustNewEngine(t, cfg, Options{
			Notifier:     notifier,
			Clock:        clock,
			ScreenReader: reader,
		})

		child := childWorkingTerminal("t1")
		mustHandle(t, engine, snapshotMessage(child))
		clock.Advance(time.Minute)
		engine.CheckStuck(clock.Now())
		clock.Advance(15 * time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 1 {
			t.Fatalf("first stuck = %d, want 1", got)
		}

		clock.Advance(time.Minute)
		mustHandle(t, engine, missedMessage(child))
		clock.Advance(time.Minute)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 1 {
			t.Fatalf("stuck inside preserved cooldown = %d, want 1", got)
		}
		if calls := reader.Calls(); len(calls) != 2 {
			t.Fatalf("screen reads inside preserved cooldown = %v, want 2", calls)
		}

		clock.Advance(8 * time.Minute)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 1 {
			t.Fatalf("notification before fresh confirmation = %d, want 1", got)
		}
		clock.Advance(15 * time.Second)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 2 {
			t.Fatalf("stuck after preserved cooldown = %d, want 2", got)
		}
	})

	t.Run("run uses injected ticker without sleeping", func(t *testing.T) {
		cfg := testConfig()
		cfg.SubagentStuckTimeoutMinutes = 1
		cfg.StuckCooldownSeconds = 300
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		probed := make(chan struct{}, 4)
		reader := &testScreenReader{fn: func(context.Context, string) (string, error) {
			probed <- struct{}{}
			return "same screen", nil
		}}
		stream := &blockingStream{
			before:  []hc.StreamMessage{snapshotMessage(childWorkingTerminal("t1"))},
			started: make(chan struct{}),
		}
		engine := mustNewEngine(t, cfg, Options{
			Notifier:           notifier,
			Clock:              clock,
			ScreenReader:       reader,
			Stream:             stream,
			StuckCheckInterval: time.Second,
		})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- engine.Run(ctx) }()

		select {
		case <-stream.started:
		case <-time.After(time.Second):
			t.Fatal("stream did not start")
		}
		ticker := clock.waitForTicker(t)
		if ticker.interval != time.Second {
			t.Fatalf("ticker interval = %v, want 1s", ticker.interval)
		}

		clock.Advance(time.Minute)
		clock.Tick()
		select {
		case <-probed:
		case <-time.After(time.Second):
			t.Fatal("baseline screen probe did not run")
		}
		clock.Advance(time.Second)
		clock.Tick()
		n := notifier.wait(t, time.Second)
		if !strings.Contains(n.Title, "可能卡住") {
			t.Fatalf("ticker notification = %+v", n)
		}

		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run() error = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("Run did not return after cancel")
		}
	})
}

func mustHandleForTest(e *Engine, msg hc.StreamMessage) {
	if err := e.HandleMessage(context.Background(), msg); err != nil {
		panic(err)
	}
}

func TestScreenSummarySelectionAndAsyncDelivery(t *testing.T) {
	t.Run("fetch disabled uses fallback", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		reader := &testScreenReader{}
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{
			Notifier:     notifier,
			ScreenReader: reader,
		})
		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "", ""))))
		if calls := reader.Calls(); len(calls) != 0 {
			t.Fatalf("reader called with fetch disabled: %v", calls)
		}
		if got := notifier.count(); got != 1 {
			t.Fatalf("notifications = %d, want 1", got)
		}
		if notifier.snapshot()[0].Body == "" {
			t.Fatal("fallback body is empty")
		}
	})

	t.Run("msg then title then screen read", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		reader := &testScreenReader{}
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{
			Notifier:           notifier,
			ScreenReader:       reader,
			FetchScreenSummary: true,
		})
		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "标题", "正文优先"))))
		if got := notifier.wait(t, time.Second).Body; got != "正文优先" {
			t.Fatalf("body = %q, want status.msg", got)
		}
		if calls := reader.Calls(); len(calls) != 0 {
			t.Fatalf("reader called with status.msg present: %v", calls)
		}

		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "question", "标题优先", ""))))
		if got := notifier.wait(t, time.Second).Body; got != "标题优先" {
			t.Fatalf("body = %q, want status.title", got)
		}
		if calls := reader.Calls(); len(calls) != 0 {
			t.Fatalf("reader called with status.title present: %v", calls)
		}
	})

	t.Run("async read never blocks handler and sanitizes output", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		cfg.Notification.SummaryMaxLines = 2
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		reader := &testScreenReader{fn: func(ctx context.Context, terminal string) (string, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return "\x1b[32mfirst line\x1b[0m\n\nsecond   line\nthird line\n$ ", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}}
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{
			Notifier:           notifier,
			ScreenReader:       reader,
			FetchScreenSummary: true,
		})

		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		done := make(chan error, 1)
		go func() {
			done <- engine.HandleMessage(context.Background(), eventMessage(
				statusEvent("t1", statusWith("blocked", "permission", "", "")),
			))
		}()

		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("screen reader was not invoked")
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("HandleMessage() error = %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("HandleMessage blocked on screen summary")
		}
		if got := notifier.count(); got != 0 {
			t.Fatalf("notification delivered before summary completed: %d", got)
		}

		close(release)
		n := notifier.wait(t, time.Second)
		if n.Body != "second line\nthird line" {
			t.Fatalf("body = %q, want last two sanitized lines", n.Body)
		}
		if calls := reader.Calls(); len(calls) != 1 || calls[0] != "t1" {
			t.Fatalf("reader calls = %v, want [t1]", calls)
		}
	})

	t.Run("reader errors and empty output keep fallback", func(t *testing.T) {
		for _, fn := range []func(context.Context, string) (string, error){
			func(context.Context, string) (string, error) { return "", errors.New("boom") },
			func(context.Context, string) (string, error) { return "", nil },
		} {
			cfg := immediateBlockedConfig()
			reader := &testScreenReader{fn: fn}
			notifier := newFakeNotifier()
			engine := mustNewEngine(t, cfg, Options{
				Notifier:           notifier,
				ScreenReader:       reader,
				FetchScreenSummary: true,
			})
			mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
			mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "", ""))))
			n := notifier.wait(t, time.Second)
			if n.Body == "" {
				t.Fatal("fallback body is empty")
			}
		}
	})

	t.Run("close delivers fallback for canceled in-flight read", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		started := make(chan struct{}, 1)
		reader := &testScreenReader{fn: func(ctx context.Context, terminal string) (string, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return "", ctx.Err()
		}}
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{
			Notifier:           notifier,
			ScreenReader:       reader,
			FetchScreenSummary: true,
		})
		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "", ""))))
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("screen reader was not invoked")
		}
		if err := engine.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		n := notifier.wait(t, time.Second)
		if n.Body == "" {
			t.Fatal("fallback body is empty after canceled read")
		}
	})

	t.Run("snapshot mute and local scope never read screen", func(t *testing.T) {
		cfg := testConfig()
		cfg.Scope = config.ScopeLocal
		reader := &testScreenReader{}
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{
			Notifier:           notifier,
			ScreenReader:       reader,
			FetchScreenSummary: true,
		})

		blocked := childWorkingTerminal("t1")
		blocked.Status = statusWith("blocked", "permission", "", "")

		muted := childWorkingTerminal("t2")
		muted.Labels[LabelNotice] = "mute"
		muted.Status = nil

		remote := childWorkingTerminal("box/t7")
		remote.Status = nil
		mustHandle(t, engine, snapshotMessage(blocked, muted, remote))
		mustHandle(t, engine, eventMessage(statusEvent("t2", statusWith("blocked", "permission", "", ""))))
		mustHandle(t, engine, eventMessage(statusEvent("box/t7", statusWith("blocked", "permission", "", ""))))

		// Let any (incorrectly queued) summary job run before asserting.
		mustHandle(t, engine, heartbeatMessage(1))
		if calls := reader.Calls(); len(calls) != 0 {
			t.Fatalf("reader calls = %v, want none", calls)
		}
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications = %d, want 0", got)
		}
	})

	t.Run("urgent summary jobs take priority", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		reader := &testScreenReader{fn: func(ctx context.Context, terminal string) (string, error) {
			if terminal == "a" {
				once.Do(func() {
					started <- struct{}{}
					<-release
				})
			}
			return "summary " + terminal, nil
		}}
		notifier := newFakeNotifier()
		pool := newSummaryPool(
			context.Background(),
			1,
			8,
			reader,
			notifier,
			discardLogger(),
			time.Second,
			3,
			280,
		)
		defer pool.close()

		candidate := func(key string, urgent bool) notificationCandidate {
			level := bark.LevelActive
			if urgent {
				level = bark.LevelTimeSensitive
			}
			return notificationCandidate{
				notification: bark.Notification{
					Title: key,
					Body:  "fallback",
					Level: level,
				},
				terminalKey: key,
				needSummary: true,
				urgent:      urgent,
			}
		}
		if !pool.submit(context.Background(), candidate("a", false)) {
			t.Fatal("failed to submit first job")
		}
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("first job did not start")
		}
		if !pool.submit(context.Background(), candidate("u", true)) {
			t.Fatal("failed to submit urgent job")
		}
		if !pool.submit(context.Background(), candidate("b", false)) {
			t.Fatal("failed to submit normal job")
		}
		close(release)

		order := []string{
			notifier.wait(t, time.Second).Title,
			notifier.wait(t, time.Second).Title,
			notifier.wait(t, time.Second).Title,
		}
		want := []string{"a", "u", "b"}
		for i := range want {
			if order[i] != want[i] {
				t.Fatalf("summary order = %v, want %v", order, want)
			}
		}
	})
}

func TestNotificationFormattingAndSanitization(t *testing.T) {
	cfg := testConfig()
	cfg.Notification.SummaryMaxLines = 3
	cfg.Notification.SummaryMaxChars = 48
	cfg.Notification.GroupPrefix = "alerts/"
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{
		Notifier: notifier,
		Clock:    clock,
		Icon:     "https://example.com/herdr.png",
	})

	terminal := mainWorkingTerminal("t7")
	terminal.Cwd = "/work/project-alpha"
	terminal.Title = "修复构建"
	mustHandle(t, engine, snapshotMessage(terminal))
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t7", &hc.Status{
		State: "done",
		Title: "构建完成",
		Msg:   "\x1b[31m构建\x1b[0m 已通过\x00，\n\n\n第二行   内容",
	})))

	n := notifier.wait(t, time.Second)
	if n.Title != "✅ 主 Agent 完成 · devbox" {
		t.Errorf("title = %q", n.Title)
	}
	if n.Subtitle != "project-alpha · t7 · 构建完成" {
		t.Errorf("subtitle = %q", n.Subtitle)
	}
	if strings.ContainsAny(n.Body, "\x1b\x00") || !strings.Contains(n.Body, "构建 已通过") || !strings.Contains(n.Body, "第二行 内容") {
		t.Errorf("body was not sanitized: %q", n.Body)
	}
	if utf8.RuneCountInString(n.Body) > cfg.Notification.SummaryMaxChars {
		t.Errorf("body rune count = %d, want <= %d", utf8.RuneCountInString(n.Body), cfg.Notification.SummaryMaxChars)
	}
	if strings.Count(n.Body, "\n") > 2 {
		t.Errorf("body has more than 3 lines: %q", n.Body)
	}
	if n.Group != "alerts/devbox" {
		t.Errorf("group = %q", n.Group)
	}
	if n.Level != bark.LevelActive || n.Sound != "default" || n.Icon != "https://example.com/herdr.png" {
		t.Errorf("payload fields = %+v", n)
	}

	t.Run("subtitle omits missing fields without separators", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})
		terminal := mainWorkingTerminal("t8")
		terminal.Cwd = "/"
		mustHandle(t, engine, snapshotMessage(terminal))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t8", status("done"))))
		n := notifier.wait(t, time.Second)
		if n.Subtitle != "t8" {
			t.Fatalf("subtitle = %q, want just t8", n.Subtitle)
		}
	})

	t.Run("blocked kind is used when status title is absent", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		child := childWorkingTerminal("t1")
		child.Cwd = "/work/project-alpha"
		mustHandle(t, engine, snapshotMessage(child))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "", "允许吗"))))
		n := notifier.wait(t, time.Second)
		if n.Subtitle != "project-alpha · t1 · permission" {
			t.Fatalf("subtitle = %q, want blocked kind", n.Subtitle)
		}
	})

	t.Run("utf8 truncation stays valid", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		cfg.Notification.SummaryMaxChars = 10
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "", "你好世界🙂这是一个很长的中文摘要"))))
		n := notifier.wait(t, time.Second)
		if !utf8.ValidString(n.Body) {
			t.Fatalf("body is not valid UTF-8: %q", n.Body)
		}
		if got := utf8.RuneCountInString(n.Body); got > 10 {
			t.Fatalf("body runes = %d, want <= 10", got)
		}
	})
}
