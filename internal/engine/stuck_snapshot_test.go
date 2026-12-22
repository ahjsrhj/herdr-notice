package engine

import (
	"context"
	"sync"
	"testing"
	"time"
)

type testScreenSnapshotReader struct {
	mu            sync.Mutex
	summaryCalls  int
	snapshotCalls int
	snapshots     []string
}

func (r *testScreenSnapshotReader) ReadScreenSummary(context.Context, string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.summaryCalls++
	return "fixed bottom status\n> _", nil
}

func (r *testScreenSnapshotReader) ReadScreenSnapshot(context.Context, string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	index := r.snapshotCalls
	r.snapshotCalls++
	if len(r.snapshots) == 0 {
		return "", nil
	}
	if index >= len(r.snapshots) {
		index = len(r.snapshots) - 1
	}
	return r.snapshots[index], nil
}

func (r *testScreenSnapshotReader) counts() (summary, snapshot int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.summaryCalls, r.snapshotCalls
}

func TestStuckScreenProbePrefersFullScreenSnapshotReader(t *testing.T) {
	cfg := testConfig()
	cfg.SubagentStuckTimeoutMinutes = 1
	cfg.StuckCooldownSeconds = 300
	clock := newFakeClock(testBaseTime)
	notifier := newFakeNotifier()
	reader := &testScreenSnapshotReader{
		snapshots: []string{
			"top: step one\nmiddle: reading\nfixed bottom status\n> _",
			"top: step two\nmiddle: writing\nfixed bottom status\n> _",
		},
	}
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
		t.Fatalf("changed full-screen notifications = %d, want 0", got)
	}

	summaryCalls, snapshotCalls := reader.counts()
	if summaryCalls != 0 || snapshotCalls != 2 {
		t.Fatalf("reader calls summary=%d snapshot=%d, want 0 and 2", summaryCalls, snapshotCalls)
	}
	state := findSnapshot(t, engine.Snapshot(), "t1")
	if !state.LastActivityAt.Equal(clock.Now()) {
		t.Fatalf("last activity = %v, want %v", state.LastActivityAt, clock.Now())
	}
	if state.Stuck {
		t.Fatal("changing full screen marked terminal as stuck")
	}
}

func TestNewHCScreenReaderImplementsSnapshotReader(t *testing.T) {
	reader := NewHCScreenReader(testConfig())
	if _, ok := reader.(ScreenSnapshotReader); !ok {
		t.Fatalf("NewHCScreenReader() type %T does not implement ScreenSnapshotReader", reader)
	}
}
