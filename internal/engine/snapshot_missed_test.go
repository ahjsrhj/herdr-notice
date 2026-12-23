package engine

import (
	"testing"
	"time"
)

func TestSnapshotAndMissedAreSilentRebuilds(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	reader := &testScreenReader{}
	engine := mustNewEngine(t, cfg, Options{
		Notifier:           notifier,
		Clock:              clock,
		ScreenReader:       reader,
		FetchScreenSummary: true,
	})

	main := liveTerminal("main")
	main.Reported = true
	main.Status = statusWith("blocked", "permission", "", "")

	child := liveTerminal("child")
	child.Parent = ptr("main")
	child.Reported = true
	child.Status = statusWith("error", "", "", "")

	shell := liveTerminal("shell")
	shell.State = "finished"

	mustHandle(t, engine, snapshotMessage(main, child, shell))
	if got := notifier.count(); got != 0 {
		t.Fatalf("initial snapshot notifications = %d, want 0", got)
	}
	if calls := reader.Calls(); len(calls) != 0 {
		t.Fatalf("initial snapshot screen reads = %v, want none", calls)
	}

	snap := engine.Snapshot()
	if got := findSnapshot(t, snap, "main"); got.Role != RoleMain || got.CurrentStatus == nil || got.CurrentStatus.State != "blocked" {
		t.Fatalf("main snapshot state = %+v", got)
	}
	if got := findSnapshot(t, snap, "child"); got.Role != RoleSubagent || got.CurrentStatus == nil || got.CurrentStatus.State != "error" {
		t.Fatalf("child snapshot state = %+v", got)
	}
	if got := findSnapshot(t, snap, "shell"); got.Role != RoleShell || !got.Terminated {
		t.Fatalf("shell snapshot state = %+v", got)
	}

	// Duplicate status events matching the snapshot baseline must stay silent.
	mustHandle(t, engine, eventMessage(statusEvent("main", statusWith("blocked", "permission", "", ""))))
	mustHandle(t, engine, eventMessage(statusEvent("child", statusWith("error", "", "", ""))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("snapshot duplicate notifications = %d, want 0", got)
	}

	clock.Advance(5 * time.Minute)
	rebuiltMain := liveTerminal("main")
	rebuiltMain.Reported = true
	rebuiltMain.Status = status("working")
	rebuiltChild := liveTerminal("new-child")
	rebuiltChild.Parent = ptr("main")
	rebuiltChild.Reported = true
	rebuiltChild.Status = status("working")

	mustHandle(t, engine, missedMessage(rebuiltMain, rebuiltChild))
	if got := notifier.count(); got != 0 {
		t.Fatalf("missed rebuild notifications = %d, want 0", got)
	}
	if calls := reader.Calls(); len(calls) != 0 {
		t.Fatalf("missed rebuild screen reads = %v, want none", calls)
	}

	rebuilt := engine.Snapshot()
	if len(rebuilt.Terminals) != 2 {
		t.Fatalf("rebuilt terminals = %+v, want main and new-child", rebuilt.Terminals)
	}
	for _, removed := range []string{"child", "shell"} {
		for _, terminal := range rebuilt.Terminals {
			if terminal.Address == removed {
				t.Fatalf("terminal %q survived snapshot replacement", removed)
			}
		}
	}
	mainState := findSnapshot(t, rebuilt, "main")
	if mainState.WorkingSince == nil || !mainState.WorkingSince.Equal(clock.Now()) {
		t.Fatalf("working_since after missed = %v, want snapshot time %v", mainState.WorkingSince, clock.Now())
	}
	if !mainState.LastActivityAt.Equal(clock.Now()) {
		t.Fatalf("last_activity after missed = %v, want %v", mainState.LastActivityAt, clock.Now())
	}

	mustHandle(t, engine, eventMessage(statusEvent("new-child", status("done"))))
	clock.Advance(20 * time.Second)
	done := statusWith("done", "", "完成", "已完成")
	mustHandle(t, engine, eventMessage(statusEvent("main", done)))
	if got := notifier.count(); got != 1 {
		t.Fatalf("completion after missed rebuild = %d, want 1", got)
	}
}

func TestSnapshotDoesNotSynthesizeLostForMissingTerminals(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := mainWorkingTerminal("t1")
	mustHandle(t, engine, snapshotMessage(main))
	clock.Advance(time.Minute)
	mustHandle(t, engine, missedMessage())
	if got := notifier.count(); got != 0 {
		t.Fatalf("missing terminal during rebuild produced %d notifications, want 0", got)
	}
	if got := len(engine.Snapshot().Terminals); got != 0 {
		t.Fatalf("snapshot still has %d terminals, want 0", got)
	}
}

func TestSnapshotBaselineAllowsLaterRealTransition(t *testing.T) {
	cfg := immediateBlockedConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	main := liveTerminal("t1")
	main.Reported = true
	main.Status = statusWith("blocked", "permission", "授权", "等待授权")
	mustHandle(t, engine, snapshotMessage(main))
	if got := notifier.count(); got != 0 {
		t.Fatalf("snapshot blocked notification = %d, want 0", got)
	}

	mustHandle(t, engine, eventMessage(statusEvent("t1", status("working"))))
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "再次等待"))))
	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("re-entered blocked notifications = %d, want 1", len(notes))
	}
	if notes[0].Body != "再次等待" {
		t.Fatalf("body = %q, want latest msg", notes[0].Body)
	}
}

func TestSnapshotPreservesLifecycleAndLastActivityForSameTerminal(t *testing.T) {
	cfg := testConfig()
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	terminal := mainWorkingTerminal("t1")
	mustHandle(t, engine, snapshotMessage(terminal))
	before := findSnapshot(t, engine.Snapshot(), "t1")
	clock.Advance(30 * time.Second)

	terminal.Status = statusWith("blocked", "permission", "", "")
	mustHandle(t, engine, missedMessage(terminal))
	after := findSnapshot(t, engine.Snapshot(), "t1")
	if after.Lifecycle != before.Lifecycle {
		t.Fatalf("lifecycle changed across snapshot: %d -> %d", before.Lifecycle, after.Lifecycle)
	}
	if after.Working {
		t.Fatalf("snapshot rebuild should clear pending working cycle: %+v", after)
	}
	if after.WorkingSince != nil {
		t.Fatalf("working_since = %v, want nil for blocked snapshot", after.WorkingSince)
	}
	if got := notifier.count(); got != 0 {
		t.Fatalf("reconnect snapshot notification = %d, want 0", got)
	}
}

func TestSnapshotFiltersBeforeStateAndScreenRead(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = "local"
	notifier := newFakeNotifier()
	reader := &testScreenReader{}
	engine := mustNewEngine(t, cfg, Options{
		Notifier:           notifier,
		ScreenReader:       reader,
		FetchScreenSummary: true,
	})

	local := liveTerminal("t1")
	local.Reported = true
	local.Status = statusWith("blocked", "permission", "", "")
	remote := liveTerminal("box/t7")
	remote.Reported = true
	remote.Status = statusWith("blocked", "permission", "", "")

	mustHandle(t, engine, snapshotMessage(local, remote))
	if got := len(engine.Snapshot().Terminals); got != 1 {
		t.Fatalf("snapshot tracked %d terminals, want 1", got)
	}
	if calls := reader.Calls(); len(calls) != 0 {
		t.Fatalf("screen reads on snapshot = %v, want none", calls)
	}
	if got := notifier.count(); got != 0 {
		t.Fatalf("snapshot notifications = %d, want 0", got)
	}
}
