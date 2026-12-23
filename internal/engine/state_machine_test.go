package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

func TestMainCompletionAndWorkingThreshold(t *testing.T) {
	t.Run("working to done after threshold", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{
			Notifier: notifier,
			Clock:    clock,
			Icon:     "https://example.com/icon.png",
		})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		done := status("done")
		mustHandle(t, engine, eventMessage(statusEvent("t1", done)))

		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("notifications = %d, want 1", len(notes))
		}
		n := notes[0]
		if n.Title != "✅ 主 Agent 完成 · devbox" {
			t.Errorf("title = %q", n.Title)
		}
		if n.Level != bark.LevelActive {
			t.Errorf("level = %q, want active", n.Level)
		}
		if n.Group != "herdr-notice/devbox" {
			t.Errorf("group = %q", n.Group)
		}
		if n.Sound != "default" {
			t.Errorf("sound = %q, want default", n.Sound)
		}
		if n.Icon != "https://example.com/icon.png" {
			t.Errorf("icon = %q", n.Icon)
		}
		if n.Body == "" || strings.Contains(n.Subtitle, " ·  · ") {
			t.Errorf("body/subtitle = %q / %q", n.Body, n.Subtitle)
		}

		state := findSnapshot(t, engine.Snapshot(), "t1")
		if !state.AlreadyNotifiedDone || state.Role != RoleMain || state.CurrentStatus == nil || state.CurrentStatus.State != "done" {
			t.Fatalf("state after done = %+v", state)
		}

		// Clearing status and finishing normally must not duplicate done.
		mustHandle(t, engine, eventMessage(clearStatusEvent("t1")))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("notifications after clear/finished duplicates = %d, want 1", got)
		}
	})

	t.Run("working to done below threshold", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(5 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))
		mustHandle(t, engine, eventMessage(clearStatusEvent("t1")))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 0 {
			t.Fatalf("short task notifications = %d, want 0", got)
		}
	})

	t.Run("status clear before finished uses cached working cycle", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		initial := findSnapshot(t, engine.Snapshot(), "t1")
		if initial.WorkingSince == nil {
			t.Fatal("working_since was not set on snapshot")
		}
		workingSince := *initial.WorkingSince

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(clearStatusEvent("t1")))
		cleared := findSnapshot(t, engine.Snapshot(), "t1")
		if cleared.CurrentStatus != nil {
			t.Fatalf("current status after clear = %+v, want nil", cleared.CurrentStatus)
		}
		if cleared.LastStatus == nil || cleared.LastStatus.State != "working" {
			t.Fatalf("last status after clear = %+v, want working", cleared.LastStatus)
		}
		if !cleared.Working || cleared.WorkingSince == nil || !cleared.WorkingSince.Equal(workingSince) {
			t.Fatalf("working cycle after clear = %+v, want preserved", cleared)
		}

		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("notifications = %d, want 1", got)
		}
		if got := notifier.snapshot()[0].Level; got != bark.LevelActive {
			t.Fatalf("level = %q, want active", got)
		}

		mustHandle(t, engine, eventMessage(removedEvent("t1")))
		if got := notifier.count(); got != 1 {
			t.Fatalf("removed after finished produced a notification: %d", got)
		}
	})

	t.Run("status clear before short finished", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(5 * time.Second)
		mustHandle(t, engine, eventMessage(clearStatusEvent("t1")))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 0 {
			t.Fatalf("short clear/finished notifications = %d, want 0", got)
		}
	})

	t.Run("minimum zero", func(t *testing.T) {
		cfg := testConfig()
		cfg.MinWorkingSeconds = 0
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("min=0 notifications = %d, want 1", got)
		}
	})

	t.Run("normal finished without done reports once", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("normal finished notifications = %d, want 1", got)
		}
	})

	t.Run("normal finished without work cycle is silent", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})

		terminal := liveTerminal("t1")
		terminal.Reported = true
		mustHandle(t, engine, snapshotMessage(terminal))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 0 {
			t.Fatalf("no-cycle finished notifications = %d, want 0", got)
		}
	})

	t.Run("notify on idle enabled", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{
			Notifier:     notifier,
			Clock:        clock,
			NotifyOnIdle: true,
		})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("idle"))))
		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("idle notifications = %d, want 1", len(notes))
		}
		if !strings.Contains(notes[0].Title, "空闲") || notes[0].Level != bark.LevelActive {
			t.Fatalf("idle notification = %+v", notes[0])
		}
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("finished after notified idle duplicated: %d", got)
		}
	})

	t.Run("notify on idle disabled", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("idle"))))
		if got := notifier.count(); got != 0 {
			t.Fatalf("idle notification was sent while disabled: %d", got)
		}
		// The normal-exit fallback still reports once because no done
		// notification was emitted for this qualifying work cycle.
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("normal finished after disabled idle = %d, want 1", got)
		}
	})
}

func TestMainUrgentTransitions(t *testing.T) {
	t.Run("blocked error and kind transitions", func(t *testing.T) {
		cfg := testConfig()
		cfg.BlockedAuthConfirmationSeconds = 0
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))

		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许访问目录吗？"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "重复事件"))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("duplicate permission notifications = %d, want 1", got)
		}
		n := notifier.snapshot()[0]
		if n.Title != "⛔ 主 Agent 需要授权 · devbox" || n.Level != bark.LevelTimeSensitive || n.Body != "允许访问目录吗？" {
			t.Fatalf("permission notification = %+v", n)
		}

		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "question", "提问", "请回答"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "auth", "认证", "请登录"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "future-kind", "未知", "未知阻塞"))))
		if got := notifier.count(); got != 4 {
			t.Fatalf("blocked kind notifications = %d, want 4", got)
		}

		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("error", "", "错误", "构建失败"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("error", "", "错误", "重复错误"))))
		if got := notifier.count(); got != 5 {
			t.Fatalf("error notifications = %d, want 5", got)
		}
		last := notifier.snapshot()[4]
		if last.Title != "❌ 主 Agent 出错 · devbox" || last.Body != "构建失败" {
			t.Fatalf("error notification = %+v", last)
		}
	})

	t.Run("abnormal exit", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))

		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(2))))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(2))))
		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("abnormal exit notifications = %d, want 1", len(notes))
		}
		if !strings.Contains(notes[0].Title, "异常退出") || notes[0].Level != bark.LevelTimeSensitive {
			t.Fatalf("abnormal exit notification = %+v", notes[0])
		}
		if !strings.Contains(notes[0].Body, "exit_code=2") {
			t.Fatalf("abnormal exit body = %q", notes[0].Body)
		}
	})

	t.Run("killed exit is silent", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "killed", ptr(1))))
		if got := notifier.count(); got != 0 {
			t.Fatalf("killed main notifications = %d, want 0", got)
		}
	})

	t.Run("lost is once and blocks later events", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))

		mustHandle(t, engine, eventMessage(lostEvent("t1", "holder_lost")))
		mustHandle(t, engine, eventMessage(lostEvent("t1", "holder_lost")))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		mustHandle(t, engine, eventMessage(removedEvent("t1")))
		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("lost notifications = %d, want 1", len(notes))
		}
		if !strings.Contains(notes[0].Title, "失联") || notes[0].Level != bark.LevelTimeSensitive {
			t.Fatalf("lost notification = %+v", notes[0])
		}
	})

	t.Run("normal finish after blocked has no completion", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "请允许"))))
		mustHandle(t, engine, eventMessage(clearStatusEvent("t1")))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("blocked + finished notifications = %d, want 1", got)
		}
	})

	t.Run("blocked then done does not resurrect completion", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "请允许"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("blocked/done/finished notifications = %d, want only blocked", got)
		}
	})

	t.Run("new working cycle after blocked can complete", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "请允许"))))
		clock.Advance(time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("working"))))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))
		if got := notifier.count(); got != 2 {
			t.Fatalf("blocked + new cycle done notifications = %d, want 2", got)
		}
		if got := notifier.snapshot()[1].Level; got != bark.LevelActive {
			t.Fatalf("second notification level = %q, want active", got)
		}
	})
}

func TestSubagentRules(t *testing.T) {
	tests := []struct {
		name       string
		event      hc.Event
		wantNotes  int
		wantUrgent bool
	}{
		{
			name:      "done never notifies",
			event:     statusEvent("t1", status("done")),
			wantNotes: 0,
		},
		{
			name:      "idle never notifies",
			event:     statusEvent("t1", status("idle")),
			wantNotes: 0,
		},
		{
			name:      "normal finished never notifies",
			event:     finishedEvent("t1", "exited", ptr(0)),
			wantNotes: 0,
		},
		{
			name:      "parent kill never notifies",
			event:     finishedEvent("t1", "killed", ptr(1)),
			wantNotes: 0,
		},
		{
			name:       "blocked permission notifies",
			event:      statusEvent("t1", statusWith("blocked", "permission", "授权", "允许吗")),
			wantNotes:  1,
			wantUrgent: true,
		},
		{
			name:       "blocked question notifies",
			event:      statusEvent("t1", statusWith("blocked", "question", "提问", "选哪个")),
			wantNotes:  1,
			wantUrgent: true,
		},
		{
			name:       "blocked auth notifies",
			event:      statusEvent("t1", statusWith("blocked", "auth", "认证", "请登录")),
			wantNotes:  1,
			wantUrgent: true,
		},
		{
			name:       "blocked unknown kind notifies",
			event:      statusEvent("t1", statusWith("blocked", "future", "阻塞", "未知阻塞")),
			wantNotes:  1,
			wantUrgent: true,
		},
		{
			name:       "error notifies",
			event:      statusEvent("t1", statusWith("error", "", "错误", "失败")),
			wantNotes:  1,
			wantUrgent: true,
		},
		{
			name:       "abnormal exit notifies",
			event:      finishedEvent("t1", "exited", ptr(1)),
			wantNotes:  1,
			wantUrgent: true,
		},
		{
			name:       "lost notifies",
			event:      lostEvent("t1", "holder_lost"),
			wantNotes:  1,
			wantUrgent: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.BlockedAuthConfirmationSeconds = 0
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})
			mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
			clock.Advance(20 * time.Second)
			mustHandle(t, engine, eventMessage(test.event))
			if got := notifier.count(); got != test.wantNotes {
				t.Fatalf("notifications = %d, want %d", got, test.wantNotes)
			}
			if test.wantUrgent && notifier.snapshot()[0].Level != bark.LevelTimeSensitive {
				t.Fatalf("level = %q, want timeSensitive", notifier.snapshot()[0].Level)
			}
		})
	}

	t.Run("duplicate blocked and kind change", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "重复"))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("duplicate child blocked = %d, want 1", got)
		}
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "question", "提问", "回答"))))
		if got := notifier.count(); got != 2 {
			t.Fatalf("kind change notifications = %d, want 2", got)
		}
	})
}

func TestWorkingCycleSurvivesMetadataHeartbeatAndClear(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	workingSince := *findSnapshot(t, engine.Snapshot(), "t1").WorkingSince

	clock.Advance(3 * time.Second)
	mustHandle(t, engine, eventMessage(titleEvent("t1", "new title")))
	mustHandle(t, engine, eventMessage(turnEvent("t1", 1, "done")))
	mustHandle(t, engine, eventMessage(labelsEvent("t1", map[string]string{"unrelated": "yes"}, nil)))
	mustHandle(t, engine, heartbeatMessage(100))
	clock.Advance(2 * time.Second)
	mustHandle(t, engine, eventMessage(clearStatusEvent("t1")))

	state := findSnapshot(t, engine.Snapshot(), "t1")
	if state.WorkingSince == nil || !state.WorkingSince.Equal(workingSince) {
		t.Fatalf("working_since = %v, want %v", state.WorkingSince, workingSince)
	}
	if state.CurrentStatus != nil || state.LastStatus == nil || state.LastStatus.State != "working" {
		t.Fatalf("status after clear = current %+v last %+v", state.CurrentStatus, state.LastStatus)
	}

	clock.Advance(15 * time.Second)
	mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("notifications after metadata/heartbeat/clear = %d, want 1", got)
	}
}

func TestDeduplicationCooldownAndLifecycle(t *testing.T) {
	cfg := immediateBlockedConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许"))))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "重复"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("duplicate blocked = %d, want 1", got)
	}

	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("error", "", "错误", "失败"))))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("error", "", "错误", "重复"))))
	if got := notifier.count(); got != 2 {
		t.Fatalf("duplicate error = %d, want 2", got)
	}

	// Leaving and re-entering the same state invalidates the old fingerprint.
	mustHandle(t, engine, eventMessage(statusEvent("t1", status("working"))))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "再次"))))
	if got := notifier.count(); got != 3 {
		t.Fatalf("re-entered blocked = %d, want 3", got)
	}

	// A policy/role baseline reset suppresses an immediate duplicate but does
	// not suppress a later genuine re-entry.
	mustHandle(t, engine, eventMessage(labelsEvent("t1", map[string]string{LabelNotice: "all"}, nil)))
	if got := notifier.count(); got != 3 {
		t.Fatalf("policy change itself produced a notification: %d", got)
	}
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "仍然"))))
	if got := notifier.count(); got != 3 {
		t.Fatalf("duplicate after policy baseline reset = %d, want 3", got)
	}

	mustHandle(t, engine, eventMessage(lostEvent("t1", "holder_lost")))
	mustHandle(t, engine, eventMessage(removedEvent("t1")))
	mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
	if got := notifier.count(); got != 4 {
		t.Fatalf("lost/removed/finished notifications = %d, want 4", got)
	}

	restarted := childWorkingTerminal("t1")
	restarted.Parent = ptr("main-agent")
	mustHandle(t, engine, eventMessage(restartedEvent(restarted)))
	state := findSnapshot(t, engine.Snapshot(), "t1")
	if state.Lifecycle != 1 {
		t.Fatalf("lifecycle after removed/restarted = %d, want 1", state.Lifecycle)
	}
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "新生命周期"))))
	if got := notifier.count(); got != 5 {
		t.Fatalf("new lifecycle blocked = %d, want 5", got)
	}
}

func TestRestartedIncrementsTrackedLifecycle(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier})

	mustHandle(t, engine, snapshotMessage(childWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(restartedEvent(childWorkingTerminal("t1"))))
	state := findSnapshot(t, engine.Snapshot(), "t1")
	if state.Lifecycle != 2 {
		t.Fatalf("lifecycle after restarted = %d, want 2", state.Lifecycle)
	}
}

func TestBlockedCooldownSurvivesSnapshotReconnect(t *testing.T) {
	cfg := immediateBlockedConfig()
	cfg.SubagentStuckTimeoutMinutes = 0
	cfg.StuckCooldownSeconds = 300
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	child := childWorkingTerminal("t1")
	mustHandle(t, engine, snapshotMessage(child))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "第一次"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("initial blocked = %d, want 1", got)
	}

	clock.Advance(10 * time.Second)
	mustHandle(t, engine, missedMessage(childWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "冷却内"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("blocked inside preserved cooldown = %d, want 1", got)
	}

	clock.Advance(5 * time.Minute)
	mustHandle(t, engine, eventMessage(statusEvent("t1", status("working"))))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "冷却后"))))
	if got := notifier.count(); got != 2 {
		t.Fatalf("blocked after cooldown = %d, want 2", got)
	}
}

func TestNewUsesDocumentedDefaultsForZeroConfig(t *testing.T) {
	engine := mustNewEngine(t, config.Config{}, Options{})
	if engine.minWorking != 15*time.Second {
		t.Fatalf("minWorking = %v, want 15s", engine.minWorking)
	}
	if engine.stuckTimeout != 10*time.Minute {
		t.Fatalf("stuckTimeout = %v, want 10m", engine.stuckTimeout)
	}
	if engine.stuckCooldown != 300*time.Second {
		t.Fatalf("stuckCooldown = %v, want 300s", engine.stuckCooldown)
	}
	if engine.blockedGrace != 10*time.Second {
		t.Fatalf("blockedGrace = %v, want 10s", engine.blockedGrace)
	}
	if !engine.suppressMainDoneWithActiveSubagents {
		t.Fatal("suppressMainDoneWithActiveSubagents = false, want true")
	}
}

func TestNoticePolicyOverrides(t *testing.T) {
	t.Run("child stuck-only suppresses immediate alerts", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		child := childWorkingTerminal("t1")
		child.Labels[LabelNotice] = "stuck-only"
		mustHandle(t, engine, snapshotMessage(child))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("error", "", "错误", "失败"))))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(1))))
		mustHandle(t, engine, eventMessage(lostEvent("t1", "holder_lost")))
		if got := notifier.count(); got != 0 {
			t.Fatalf("stuck-only immediate notifications = %d, want 0", got)
		}
	})

	t.Run("mute suppresses everything including stuck", func(t *testing.T) {
		cfg := testConfig()
		cfg.SubagentStuckTimeoutMinutes = 1
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})
		child := childWorkingTerminal("t1")
		child.Labels[LabelNotice] = "mute"
		mustHandle(t, engine, snapshotMessage(child))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许"))))
		clock.Advance(2 * time.Minute)
		engine.CheckStuck(clock.Now())
		if got := notifier.count(); got != 0 {
			t.Fatalf("muted notifications = %d, want 0", got)
		}
	})

	t.Run("child all keeps hard constraints", func(t *testing.T) {
		cfg := immediateBlockedConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})
		child := childWorkingTerminal("t1")
		child.Labels[LabelNotice] = "all"
		mustHandle(t, engine, snapshotMessage(child))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("idle"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许"))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("child all after done/idle/blocked = %d, want 1", got)
		}
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "killed", ptr(1))))
		if got := notifier.count(); got != 1 {
			t.Fatalf("child all killed = %d, want 1", got)
		}
	})

	t.Run("shell all explicit rules", func(t *testing.T) {
		cases := []struct {
			name        string
			event       hc.Event
			wantNotes   int
			wantLevel   bark.Level
			wantInTitle string
		}{
			{
				name:        "normal exit",
				event:       finishedEvent("t1", "exited", ptr(0)),
				wantNotes:   1,
				wantLevel:   bark.LevelActive,
				wantInTitle: "终端完成",
			},
			{
				name:        "abnormal exit",
				event:       finishedEvent("t1", "exited", ptr(1)),
				wantNotes:   1,
				wantLevel:   bark.LevelTimeSensitive,
				wantInTitle: "异常退出",
			},
			{
				name:        "lost",
				event:       lostEvent("t1", "holder_lost"),
				wantNotes:   1,
				wantLevel:   bark.LevelTimeSensitive,
				wantInTitle: "失联",
			},
			{
				name:      "killed",
				event:     finishedEvent("t1", "killed", ptr(1)),
				wantNotes: 0,
			},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				cfg := testConfig()
				notifier := newFakeNotifier()
				engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
				shell := liveTerminal("t1")
				shell.Labels[LabelNotice] = "all"
				mustHandle(t, engine, snapshotMessage(shell))
				mustHandle(t, engine, eventMessage(test.event))
				if got := notifier.count(); got != test.wantNotes {
					t.Fatalf("notifications = %d, want %d", got, test.wantNotes)
				}
				if test.wantNotes > 0 {
					n := notifier.snapshot()[0]
					if n.Level != test.wantLevel || !strings.Contains(n.Title, test.wantInTitle) {
						t.Fatalf("notification = %+v", n)
					}
				}
			})
		}
	})

	t.Run("shell default remains silent", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier})
		mustHandle(t, engine, snapshotMessage(liveTerminal("t1")))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(0))))
		mustHandle(t, engine, eventMessage(finishedEvent("t2", "exited", ptr(1))))
		mustHandle(t, engine, eventMessage(lostEvent("t3", "holder_lost")))
		if got := notifier.count(); got != 0 {
			t.Fatalf("default shell notifications = %d, want 0", got)
		}
	})

	t.Run("main stuck-only suppresses all immediate notifications", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})
		main := mainWorkingTerminal("t1")
		main.Labels[LabelNotice] = "stuck-only"
		mustHandle(t, engine, snapshotMessage(main))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许"))))
		mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("error", "", "错误", "失败"))))
		mustHandle(t, engine, eventMessage(finishedEvent("t1", "exited", ptr(1))))
		if got := notifier.count(); got != 0 {
			t.Fatalf("main stuck-only notifications = %d, want 0", got)
		}
	})
}

func TestClassifyExit(t *testing.T) {
	cases := []struct {
		name       string
		reason     string
		exitCode   *int
		signal     *int
		wantKilled bool
		wantAbn    bool
		wantNormal bool
	}{
		{name: "killed overrides exit code", reason: "killed", exitCode: ptr(1), wantKilled: true},
		{name: "killed without code", reason: "killed", wantKilled: true},
		{name: "nonzero exit", reason: "exited", exitCode: ptr(2), wantAbn: true},
		{name: "zero exit", reason: "exited", exitCode: ptr(0), wantNormal: true},
		{name: "exited nil code", reason: "exited", wantNormal: true},
		{name: "signaled", reason: "signaled", signal: ptr(9), wantAbn: true},
		{name: "holder lost finished", reason: "holder_lost", wantAbn: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			killed, abnormal, normal := classifyExit(test.reason, test.exitCode, test.signal)
			if killed != test.wantKilled || abnormal != test.wantAbn || normal != test.wantNormal {
				t.Fatalf("classifyExit = (%v,%v,%v), want (%v,%v,%v)",
					killed, abnormal, normal, test.wantKilled, test.wantAbn, test.wantNormal)
			}
		})
	}
}

func TestScopeAllMachineFilterConfigUsesLocalMachine(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = config.ScopeAll
	cfg.MachineName = "Center"
	cfg.Machines.Allow = []string{"center"}
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	t1 := mainWorkingTerminal("t1")
	mustHandle(t, engine, snapshotMessage(t1))
	if len(engine.Snapshot().Terminals) != 1 {
		t.Fatalf("local machine was filtered out: %+v", engine.Snapshot())
	}
}
