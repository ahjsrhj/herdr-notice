package engine

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/notifier/cooldown"
)

type cooldownRecordingSink struct {
	mu    sync.Mutex
	notes []bark.Notification
}

func (s *cooldownRecordingSink) Enqueue(n bark.Notification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notes = append(s.notes, n)
	return nil
}

func (s *cooldownRecordingSink) snapshot() []bark.Notification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bark.Notification(nil), s.notes...)
}

func TestEngineNotificationsFlowThroughCooldownAggregation(t *testing.T) {
	cfg := testConfig()
	cfg.MinWorkingSeconds = 0
	cfg.BlockedAuthConfirmationSeconds = 10
	cfg.Bark.Endpoints = []config.BarkEndpoint{{
		Name:      "primary",
		Server:    "https://bark.example.invalid",
		DeviceKey: "test-key",
		Enabled:   true,
	}}
	clock := newFakeClock(testBaseTime)
	sink := &cooldownRecordingSink{}
	notifier, err := cooldown.New(sink, cooldown.Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
		Logger:   discardLogger(),
	})
	if err != nil {
		t.Fatalf("cooldown.New() error = %v", err)
	}
	engine := mustNewEngine(t, cfg, Options{
		Notifier: notifier,
		Clock:    clock,
	})

	mustHandle(t, engine, snapshotMessage(
		mainWorkingTerminal("t1"),
		mainWorkingTerminal("t2"),
		mainWorkingTerminal("t3"),
	))
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("downstream after first engine event = %d, want 1", got)
	}

	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("error", "", "构建失败", "compile failed"))))
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("urgent error bypassed cooldown; downstream = %d, want 1", got)
	}

	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t2", statusWith("blocked", "auth", "认证", "Sign in required"))))
	clock.Advance(10 * time.Second)
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("blocked notification bypassed cooldown; downstream = %d, want 1", got)
	}

	// Snapshot rebuilds must not reset per-machine cooldown or pending state.
	clock.Advance(time.Second)
	mustHandle(t, engine, missedMessage(mainWorkingTerminal("t3")))
	clock.Advance(47 * time.Second)
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("cooldown flushed without a triggering message; downstream = %d, want 1", got)
	}

	mustHandle(t, engine, eventMessage(statusEvent("t3", status("done"))))
	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream after trigger = %d, want 2", len(notes))
	}
	agg := notes[1]
	if agg.Title != "⚠️ 静默期汇总（3 条） · devbox" {
		t.Fatalf("Title = %q", agg.Title)
	}
	if agg.Level != bark.LevelTimeSensitive {
		t.Fatalf("Level = %q, want timeSensitive", agg.Level)
	}
	if agg.Audit == nil || agg.Audit.Machine != "devbox" {
		t.Fatalf("Audit = %+v", agg.Audit)
	}
	for _, want := range []string{"compile failed", "Sign in required", "t3"} {
		if !strings.Contains(agg.Body, want) {
			t.Fatalf("aggregate Body = %q, want %q", agg.Body, want)
		}
	}
}

func TestEngineCooldownIsolatedPerMachine(t *testing.T) {
	cfg := testConfig()
	cfg.Scope = config.ScopeAll
	cfg.MinWorkingSeconds = 0
	clock := newFakeClock(testBaseTime)
	sink := &cooldownRecordingSink{}
	notifier, err := cooldown.New(sink, cooldown.Options{
		Cooldown: time.Minute,
		Now:      clock.Now,
		Logger:   discardLogger(),
	})
	if err != nil {
		t.Fatalf("cooldown.New() error = %v", err)
	}
	engine := mustNewEngine(t, cfg, Options{
		Notifier: notifier,
		Clock:    clock,
	})

	mustHandle(t, engine, snapshotMessage(
		mainWorkingTerminal("t1"),
		mainWorkingTerminal("box/t2"),
	))
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))
	clock.Advance(time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("box/t2", status("done"))))

	notes := sink.snapshot()
	if len(notes) != 2 {
		t.Fatalf("downstream = %d, want 2 independent per-machine sends", len(notes))
	}
	if notes[0].Audit == nil || notes[0].Audit.Machine != "devbox" {
		t.Fatalf("local Audit = %+v", notes[0].Audit)
	}
	if notes[1].Audit == nil || notes[1].Audit.Machine != "box" {
		t.Fatalf("remote Audit = %+v", notes[1].Audit)
	}
}
