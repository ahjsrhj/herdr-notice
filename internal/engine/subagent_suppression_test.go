package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

func subagentTerminal(address, parent string, st *hc.Status) hc.Terminal {
	terminal := liveTerminal(address)
	terminal.Parent = ptr(parent)
	terminal.Status = st
	if st != nil {
		terminal.Reported = true
	}
	return terminal
}

func TestMainCompletionSuppressedByActiveSubagents(t *testing.T) {
	t.Run("created child without status", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		main := mainWorkingTerminal("main")
		child := subagentTerminal("child", "main", nil)
		mustHandle(t, engine, snapshotMessage(main, child))
		start := *findSnapshot(t, engine.Snapshot(), "main").WorkingSince

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))

		if got := notifier.count(); got != 0 {
			t.Fatalf("main completion with created child = %d, want 0", got)
		}
		state := findSnapshot(t, engine.Snapshot(), "main")
		if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(start) {
			t.Fatalf("delegated_started_at = %v, want %v", state.DelegatedStartedAt, start)
		}
	})

	t.Run("live child states", func(t *testing.T) {
		for _, childState := range []string{"", "working", "blocked", "error"} {
			name := childState
			if name == "" {
				name = "empty"
			}
			t.Run(name, func(t *testing.T) {
				cfg := immediateBlockedConfig()
				notifier := newFakeNotifier()
				clock := newFakeClock(testBaseTime)
				engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

				main := mainWorkingTerminal("main")
				child := subagentTerminal("child", "main", status("working"))
				mustHandle(t, engine, snapshotMessage(main, child))
				start := *findSnapshot(t, engine.Snapshot(), "main").WorkingSince
				clock.Advance(20 * time.Second)

				wantNotes := 0
				switch childState {
				case "blocked":
					mustHandle(t, engine, eventMessage(statusEvent("child", statusWith("blocked", "permission", "授权", "允许访问吗？"))))
					wantNotes = 1
				case "error":
					mustHandle(t, engine, eventMessage(statusEvent("child", statusWith("error", "", "错误", "执行失败"))))
					wantNotes = 1
				case "":
					mustHandle(t, engine, eventMessage(statusEvent("child", &hc.Status{})))
				}
				if childState == "blocked" || childState == "error" {
					notes := notifier.snapshot()
					if len(notes) != 1 || notes[0].Level != bark.LevelTimeSensitive {
						t.Fatalf("child %s notification = %+v, want one urgent notification", childState, notes)
					}
				}

				mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
				if got := notifier.count(); got != wantNotes {
					t.Fatalf("notifications with %s child = %d, want %d", name, got, wantNotes)
				}
				state := findSnapshot(t, engine.Snapshot(), "main")
				if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(start) {
					t.Fatalf("delegated_started_at = %v, want %v", state.DelegatedStartedAt, start)
				}
			})
		}
	})
}

func TestHasActiveSubagentsStoppedDefinitions(t *testing.T) {
	tests := []struct {
		name       string
		status     *hc.Status
		state      string
		remove     bool
		wantActive bool
	}{
		{name: "created without status", wantActive: true},
		{name: "empty status", status: &hc.Status{}, wantActive: true},
		{name: "working", status: status("working"), wantActive: true},
		{name: "blocked", status: status("blocked"), wantActive: true},
		{name: "error", status: status("error"), wantActive: true},
		{name: "done", status: status("done"), wantActive: false},
		{name: "idle", status: status("idle"), wantActive: false},
		{name: "finished", state: "finished", wantActive: false},
		{name: "removed", status: status("working"), remove: true, wantActive: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			engine := mustNewEngine(t, cfg, Options{})
			main := mainWorkingTerminal("main")
			child := subagentTerminal("child", "main", tt.status)
			if tt.state != "" {
				child.State = tt.state
			}
			mustHandle(t, engine, snapshotMessage(main, child))
			if tt.remove {
				mustHandle(t, engine, eventMessage(removedEvent("child")))
			}
			if got := engine.hasActiveSubagents("main"); got != tt.wantActive {
				t.Fatalf("hasActiveSubagents(main) = %v, want %v", got, tt.wantActive)
			}
		})
	}
}

func TestResidentSubagentDoneOrIdleDoesNotSuppressMainCompletion(t *testing.T) {
	for _, childState := range []string{"done", "idle"} {
		t.Run(childState, func(t *testing.T) {
			cfg := testConfig()
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

			main := mainWorkingTerminal("main")
			child := subagentTerminal("child", "main", status(childState))
			mustHandle(t, engine, snapshotMessage(main, child))
			clock.Advance(20 * time.Second)
			mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))

			notes := notifier.snapshot()
			if len(notes) != 1 {
				t.Fatalf("main completion with %s child = %d, want 1", childState, len(notes))
			}
			if !strings.Contains(notes[0].Title, "完成") {
				t.Fatalf("completion title = %q", notes[0].Title)
			}
			if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt != nil {
				t.Fatalf("delegated_started_at = %v, want nil", state.DelegatedStartedAt)
			}
		})
	}
}

func TestMainCompletionSuppressedByGrandchild(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := mainWorkingTerminal("main")
	child := subagentTerminal("child", "main", status("done"))
	grandchild := subagentTerminal("grandchild", "child", status("working"))
	mustHandle(t, engine, snapshotMessage(main, child, grandchild))
	start := *findSnapshot(t, engine.Snapshot(), "main").WorkingSince
	clock.Advance(20 * time.Second)

	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("main completion with working grandchild = %d, want 0", got)
	}
	state := findSnapshot(t, engine.Snapshot(), "main")
	if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(start) {
		t.Fatalf("delegated_started_at = %v, want %v", state.DelegatedStartedAt, start)
	}

	mustHandle(t, engine, eventMessage(statusEvent("grandchild", status("done"))))
	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))
	clock.Advance(3 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))

	if got := notifier.count(); got != 1 {
		t.Fatalf("final completion notifications = %d, want 1", got)
	}
}

func TestMultiWaveDelegationUsesEarliestStartForShortFinalCompletion(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := mainWorkingTerminal("main")
	wave1 := subagentTerminal("wave1", "main", status("working"))
	mustHandle(t, engine, snapshotMessage(main, wave1))
	start := *findSnapshot(t, engine.Snapshot(), "main").WorkingSince

	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("wave1 suppression notifications = %d, want 0", got)
	}
	if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(start) {
		t.Fatalf("delegated_started_at after wave1 = %v, want %v", state.DelegatedStartedAt, start)
	}

	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("wave1", status("done"))))
	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))

	wave2 := subagentTerminal("wave2", "main", status("working"))
	mustHandle(t, engine, eventMessage(createdEvent(wave2)))
	clock.Advance(2 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("wave2 suppression notifications = %d, want 0", got)
	}
	if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(start) {
		t.Fatalf("delegated_started_at after wave2 = %v, want %v", state.DelegatedStartedAt, start)
	}

	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("wave2", status("done"))))
	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))
	clock.Advance(3 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))

	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("final notifications = %d, want 1: %+v", len(notes), notes)
	}
	if !strings.Contains(notes[0].Title, "完成") {
		t.Fatalf("final title = %q", notes[0].Title)
	}
	if !strings.Contains(notes[0].MessageID, fmt.Sprintf(":%d", start.UnixNano())) {
		t.Fatalf("message ID = %q, want delegated start %d", notes[0].MessageID, start.UnixNano())
	}
	state := findSnapshot(t, engine.Snapshot(), "main")
	if state.DelegatedStartedAt != nil {
		t.Fatalf("delegated_started_at after final completion = %v, want nil", state.DelegatedStartedAt)
	}

	mustHandle(t, engine, eventMessage(finishedEvent("main", "exited", ptr(0))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("finished after final completion notifications = %d, want 1", got)
	}
}

func TestWorkingToIdleSuppressionUsesDelegatedStart(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{
		Notifier:     notifier,
		Clock:        clock,
		NotifyOnIdle: true,
	})

	main := mainWorkingTerminal("main")
	child := subagentTerminal("child", "main", status("working"))
	mustHandle(t, engine, snapshotMessage(main, child))
	start := *findSnapshot(t, engine.Snapshot(), "main").WorkingSince

	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("idle"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("idle with active child notifications = %d, want 0", got)
	}

	mustHandle(t, engine, eventMessage(statusEvent("child", status("done"))))
	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))
	clock.Advance(3 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("idle"))))

	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("final idle notifications = %d, want 1", len(notes))
	}
	if !strings.Contains(notes[0].Title, "空闲") {
		t.Fatalf("idle title = %q", notes[0].Title)
	}
	if !strings.Contains(notes[0].MessageID, fmt.Sprintf(":%d", start.UnixNano())) {
		t.Fatalf("message ID = %q, want delegated start %d", notes[0].MessageID, start.UnixNano())
	}
	if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt != nil {
		t.Fatalf("delegated_started_at = %v, want nil", state.DelegatedStartedAt)
	}
}

func TestMainUrgentNotificationsIgnoreActiveSubagents(t *testing.T) {
	tests := []struct {
		name           string
		event          func() hc.Event
		wantTitle      string
		wantTerminated bool
	}{
		{
			name: "blocked",
			event: func() hc.Event {
				return statusEvent("main", statusWith("blocked", "permission", "授权", "允许访问吗？"))
			},
			wantTitle: "需要授权",
		},
		{
			name: "error",
			event: func() hc.Event {
				return statusEvent("main", statusWith("error", "", "错误", "执行失败"))
			},
			wantTitle: "出错",
		},
		{
			name: "abnormal exit",
			event: func() hc.Event {
				return finishedEvent("main", "exited", ptr(2))
			},
			wantTitle:      "异常退出",
			wantTerminated: true,
		},
		{
			name: "lost",
			event: func() hc.Event {
				return lostEvent("main", "holder_lost")
			},
			wantTitle:      "失联",
			wantTerminated: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := immediateBlockedConfig()
			notifier := newFakeNotifier()
			engine := mustNewEngine(t, cfg, Options{Notifier: notifier})

			main := mainWorkingTerminal("main")
			child := subagentTerminal("child", "main", status("working"))
			mustHandle(t, engine, snapshotMessage(main, child))
			mustHandle(t, engine, eventMessage(tt.event()))

			notes := notifier.snapshot()
			if len(notes) != 1 {
				t.Fatalf("urgent notifications = %d, want 1", len(notes))
			}
			if notes[0].Level != bark.LevelTimeSensitive || !strings.Contains(notes[0].Title, tt.wantTitle) {
				t.Fatalf("urgent notification = %+v, want title containing %q", notes[0], tt.wantTitle)
			}
			state := findSnapshot(t, engine.Snapshot(), "main")
			if state.Terminated != tt.wantTerminated {
				t.Fatalf("terminated = %v, want %v", state.Terminated, tt.wantTerminated)
			}
			if state.Terminated && state.DelegatedStartedAt != nil {
				t.Fatalf("delegated_started_at = %v, want nil", state.DelegatedStartedAt)
			}
		})
	}
}

func TestSuppressMainDoneWithActiveSubagentsDisabled(t *testing.T) {
	for _, state := range []string{"done", "idle"} {
		t.Run(state, func(t *testing.T) {
			cfg := testConfig()
			cfg.SuppressMainDoneWithActiveSubagents = false
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			engine := mustNewEngine(t, cfg, Options{
				Notifier:     notifier,
				Clock:        clock,
				NotifyOnIdle: true,
			})

			main := mainWorkingTerminal("main")
			child := subagentTerminal("child", "main", status("working"))
			mustHandle(t, engine, snapshotMessage(main, child))
			clock.Advance(20 * time.Second)
			mustHandle(t, engine, eventMessage(statusEvent("main", status(state))))

			if got := notifier.count(); got != 1 {
				t.Fatalf("old behavior notifications = %d, want 1", got)
			}
			if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt != nil {
				t.Fatalf("delegated_started_at = %v, want nil", state.DelegatedStartedAt)
			}
		})
	}
}

func TestNormalFinishedFallbackRespectsActiveSubagents(t *testing.T) {
	t.Run("active child suppresses normal finished", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		main := mainWorkingTerminal("main")
		child := subagentTerminal("child", "main", status("working"))
		mustHandle(t, engine, snapshotMessage(main, child))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(finishedEvent("main", "exited", ptr(0))))

		if got := notifier.count(); got != 0 {
			t.Fatalf("normal finished with active child notifications = %d, want 0", got)
		}
		state := findSnapshot(t, engine.Snapshot(), "main")
		if !state.Terminated || state.DelegatedStartedAt != nil {
			t.Fatalf("main state after suppressed finished = %+v", state)
		}
	})

	t.Run("stopped children allow finished fallback", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		main := mainWorkingTerminal("main")
		child := subagentTerminal("child", "main", status("working"))
		mustHandle(t, engine, snapshotMessage(main, child))
		start := *findSnapshot(t, engine.Snapshot(), "main").WorkingSince
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
		mustHandle(t, engine, eventMessage(statusEvent("child", status("done"))))
		mustHandle(t, engine, eventMessage(finishedEvent("main", "exited", ptr(0))))

		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("finished fallback notifications = %d, want 1", len(notes))
		}
		if !strings.Contains(notes[0].MessageID, fmt.Sprintf(":%d", start.UnixNano())) {
			t.Fatalf("message ID = %q, want delegated start %d", notes[0].MessageID, start.UnixNano())
		}
		if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt != nil {
			t.Fatalf("delegated_started_at = %v, want nil", state.DelegatedStartedAt)
		}
	})
}

func TestHasActiveSubagentsNormalizesScopeAllMachinePrefixes(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = config.ScopeAll
	cfg.MachineName = "center"
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := liveTerminal("devbox/t-main")
	main.Reported = true
	main.Status = status("working")
	child := subagentTerminal("devbox/t-child", "t-main", status("working"))
	grandchild := subagentTerminal("devbox/t-grandchild", "devbox/t-child", status("working"))
	unrelated := subagentTerminal("other/t-unrelated", "t-main", status("working"))
	cycleA := subagentTerminal("devbox/t-a", "devbox/t-b", status("working"))
	cycleB := subagentTerminal("devbox/t-b", "devbox/t-a", status("working"))
	mustHandle(t, engine, snapshotMessage(main, child, grandchild, unrelated, cycleA, cycleB))

	if !engine.hasActiveSubagents("devbox/t-main") {
		t.Fatal("hasActiveSubagents(devbox/t-main) = false, want true")
	}

	mustHandle(t, engine, eventMessage(statusEvent("devbox/t-child", status("done"))))
	mustHandle(t, engine, eventMessage(statusEvent("devbox/t-grandchild", status("done"))))
	if engine.hasActiveSubagents("devbox/t-main") {
		t.Fatal("hasActiveSubagents(devbox/t-main) = true after related descendants stopped")
	}

	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("devbox/t-main", status("done"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("main completion with unrelated active terminals = %d, want 1", got)
	}
}

func TestDelegatedStartedAtSurvivesSnapshotRebuild(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := mainWorkingTerminal("main")
	child := subagentTerminal("child", "main", status("working"))
	mustHandle(t, engine, snapshotMessage(main, child))
	start := *findSnapshot(t, engine.Snapshot(), "main").WorkingSince
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))

	rebuiltMain := mainWorkingTerminal("main")
	rebuiltChild := subagentTerminal("child", "main", status("done"))
	mustHandle(t, engine, missedMessage(rebuiltMain, rebuiltChild))
	state := findSnapshot(t, engine.Snapshot(), "main")
	if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(start) {
		t.Fatalf("delegated_started_at after rebuild = %v, want %v", state.DelegatedStartedAt, start)
	}

	clock.Advance(3 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("completion after rebuild notifications = %d, want 1", len(notes))
	}
	if !strings.Contains(notes[0].MessageID, fmt.Sprintf(":%d", start.UnixNano())) {
		t.Fatalf("message ID = %q, want delegated start %d", notes[0].MessageID, start.UnixNano())
	}
}

func TestSnapshotRestoresDelegatedStartAfterDaemonRestart(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := liveTerminal("main")
	main.Reported = true
	main.Status = status("done")
	child := subagentTerminal("child", "main", status("working"))
	childStart := testBaseTime.Add(-5 * time.Minute)
	child.CreatedMS = uint64(childStart.UnixMilli())

	mustHandle(t, engine, snapshotMessage(main, child))
	if got := notifier.count(); got != 0 {
		t.Fatalf("initial restart snapshot notifications = %d, want 0", got)
	}
	state := findSnapshot(t, engine.Snapshot(), "main")
	if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(childStart) {
		t.Fatalf("delegated_started_at = %v, want %v", state.DelegatedStartedAt, childStart)
	}

	mustHandle(t, engine, eventMessage(statusEvent("child", status("done"))))
	mustHandle(t, engine, eventMessage(removedEvent("child")))
	mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))
	clock.Advance(5 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))

	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("completion after restored delegation = %d, want 1", len(notes))
	}
	if elapsed := clock.Now().Sub(childStart); elapsed < 5*time.Minute {
		t.Fatalf("completion elapsed = %v, want at least 5m", elapsed)
	}
	if !strings.Contains(notes[0].MessageID, fmt.Sprintf(":%d", childStart.UnixNano())) {
		t.Fatalf("message ID = %q, want delegated start %d", notes[0].MessageID, childStart.UnixNano())
	}
	if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt != nil {
		t.Fatalf("delegated_started_at after completion = %v, want nil", state.DelegatedStartedAt)
	}

	mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))
	clock.Advance(3 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("short standalone completion notifications = %d, want 1", got)
	}
}

func TestSnapshotDoesNotRestoreDelegatedStartFromStoppedSubagents(t *testing.T) {
	tests := []struct {
		name   string
		status *hc.Status
		state  string
	}{
		{name: "done", status: status("done")},
		{name: "idle", status: status("idle")},
		{name: "finished", status: status("working"), state: "finished"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

			main := liveTerminal("main")
			main.Reported = true
			main.Status = status("done")
			child := subagentTerminal("child", "main", tt.status)
			child.State = tt.state
			child.CreatedMS = uint64(testBaseTime.Add(-5 * time.Minute).UnixMilli())

			mustHandle(t, engine, snapshotMessage(main, child))
			if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt != nil {
				t.Fatalf("delegated_started_at = %v, want nil", state.DelegatedStartedAt)
			}

			mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))
			clock.Advance(3 * time.Second)
			mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
			if got := notifier.count(); got != 0 {
				t.Fatalf("short completion notifications = %d, want 0", got)
			}
		})
	}
}

func TestSnapshotRestoresEarliestDelegatedStartFromGrandchild(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier})

	main := liveTerminal("main")
	main.Reported = true
	main.Status = status("done")
	child := subagentTerminal("child", "main", status("working"))
	child.CreatedMS = uint64(testBaseTime.Add(-3 * time.Minute).UnixMilli())
	grandchild := subagentTerminal("grandchild", "child", status("working"))
	earliest := testBaseTime.Add(-7 * time.Minute)
	grandchild.CreatedMS = uint64(earliest.UnixMilli())
	unrelated := subagentTerminal("unrelated", "other", status("working"))
	unrelated.CreatedMS = uint64(testBaseTime.Add(-20 * time.Minute).UnixMilli())

	mustHandle(t, engine, snapshotMessage(main, child, grandchild, unrelated))
	if got := notifier.count(); got != 0 {
		t.Fatalf("snapshot notifications = %d, want 0", got)
	}
	state := findSnapshot(t, engine.Snapshot(), "main")
	if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(earliest) {
		t.Fatalf("delegated_started_at = %v, want %v", state.DelegatedStartedAt, earliest)
	}
}

func TestSnapshotDelegatedStartTimestampFallbacks(t *testing.T) {
	statusStart := testBaseTime.Add(-6 * time.Minute)
	createdStart := testBaseTime.Add(-4 * time.Minute)
	tests := []struct {
		name      string
		createdMS uint64
		statusMS  *uint64
		want      time.Time
	}{
		{
			name:      "created_ms wins",
			createdMS: uint64(createdStart.UnixMilli()),
			statusMS:  ptr(uint64(statusStart.UnixMilli())),
			want:      createdStart,
		},
		{
			name:     "status_ms fallback",
			statusMS: ptr(uint64(statusStart.UnixMilli())),
			want:     statusStart,
		},
		{
			name: "snapshot time fallback",
			want: testBaseTime,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			engine := mustNewEngine(t, cfg, Options{})
			main := liveTerminal("main")
			main.Reported = true
			main.Status = status("done")
			child := subagentTerminal("child", "main", status("working"))
			child.CreatedMS = tt.createdMS
			child.StatusMS = tt.statusMS

			mustHandle(t, engine, snapshotMessage(main, child))
			state := findSnapshot(t, engine.Snapshot(), "main")
			if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(tt.want) {
				t.Fatalf("delegated_started_at = %v, want %v", state.DelegatedStartedAt, tt.want)
			}
		})
	}
}

func TestSnapshotRestoresDelegatedStartWithScopeAllMachinePrefixes(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = config.ScopeAll
	cfg.MachineName = "center"
	engine := mustNewEngine(t, cfg, Options{})

	main := liveTerminal("devbox/t-main")
	main.Reported = true
	main.Status = status("done")
	child := subagentTerminal("devbox/t-child", "t-main", status("working"))
	grandchild := subagentTerminal("devbox/t-grandchild", "devbox/t-child", status("working"))
	earliest := testBaseTime.Add(-8 * time.Minute)
	child.CreatedMS = uint64(testBaseTime.Add(-2 * time.Minute).UnixMilli())
	grandchild.CreatedMS = uint64(earliest.UnixMilli())

	mustHandle(t, engine, snapshotMessage(main, child, grandchild))
	state := findSnapshot(t, engine.Snapshot(), "devbox/t-main")
	if state.DelegatedStartedAt == nil || !state.DelegatedStartedAt.Equal(earliest) {
		t.Fatalf("delegated_started_at = %v, want %v", state.DelegatedStartedAt, earliest)
	}
}

func TestSnapshotDoesNotRestoreDelegatedStartWhenSuppressionDisabled(t *testing.T) {
	cfg := testConfig()
	cfg.SuppressMainDoneWithActiveSubagents = false
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := liveTerminal("main")
	main.Reported = true
	main.Status = status("done")
	child := subagentTerminal("child", "main", status("working"))
	child.CreatedMS = uint64(testBaseTime.Add(-5 * time.Minute).UnixMilli())

	mustHandle(t, engine, snapshotMessage(main, child))
	if state := findSnapshot(t, engine.Snapshot(), "main"); state.DelegatedStartedAt != nil {
		t.Fatalf("delegated_started_at = %v, want nil", state.DelegatedStartedAt)
	}

	mustHandle(t, engine, eventMessage(removedEvent("child")))
	mustHandle(t, engine, eventMessage(statusEvent("main", status("working"))))
	clock.Advance(3 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("main", status("done"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("short completion notifications = %d, want 0", got)
	}
}
