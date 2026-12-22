package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

func blockedAuthConfig(seconds int) config.Config {
	cfg := testConfig()
	cfg.BlockedAuthConfirmationSeconds = seconds
	return cfg
}

func blockedAuthStatus(msg string) *hc.Status {
	return statusWith("blocked", "auth", "认证", msg)
}

func TestBlockedAuthConfirmationSendsAfterWindow(t *testing.T) {
	cfg := blockedAuthConfig(10)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications before window elapsed = %d, want 0", got)
	}

	clock.Advance(9 * time.Second)
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications at 9s = %d, want 0", got)
	}
	clock.Advance(time.Second)
	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("notifications after window = %d, want 1", len(notes))
	}
	if !strings.Contains(notes[0].Title, "需要认证") || notes[0].Body != "Sign in required" {
		t.Fatalf("auth notification = %+v", notes[0])
	}
	if notes[0].Level != bark.LevelTimeSensitive {
		t.Fatalf("auth notification level = %q, want timeSensitive", notes[0].Level)
	}

	clock.Advance(30 * time.Second)
	if got := notifier.count(); got != 1 {
		t.Fatalf("notifications after expired timer = %d, want 1", got)
	}
}

func TestBlockedAuthConfirmationCancelsOnRecovery(t *testing.T) {
	for _, recovery := range []struct {
		name   string
		status *hc.Status
	}{
		{name: "idle", status: status("idle")},
		{name: "working", status: status("working")},
		{name: "done", status: status("done")},
	} {
		t.Run(recovery.name, func(t *testing.T) {
			cfg := blockedAuthConfig(10)
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

			mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
			mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
			clock.Advance(5 * time.Second)
			mustHandle(t, engine, eventMessage(statusEvent("t1", recovery.status)))
			clock.Advance(20 * time.Second)

			if got := notifier.count(); got != 0 {
				t.Fatalf("notifications after recovery to %s = %d, want 0", recovery.name, got)
			}
		})
	}
}

func TestBlockedAuthDuplicateDoesNotResetOrDuplicate(t *testing.T) {
	cfg := blockedAuthConfig(10)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
	clock.Advance(4 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Still signing in"))))
	clock.Advance(5 * time.Second)
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications at 9s after duplicate = %d, want 0", got)
	}

	clock.Advance(time.Second)
	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("notifications at original deadline = %d, want 1", len(notes))
	}
	if notes[0].Body != "Still signing in" {
		t.Fatalf("notification body = %q, want latest auth status", notes[0].Body)
	}

	mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Still signing in"))))
	clock.Advance(30 * time.Second)
	if got := notifier.count(); got != 1 {
		t.Fatalf("duplicate auth events produced %d notifications, want 1", got)
	}
}

func TestBlockedAuthConfirmationCancelsOnTerminalLifecycle(t *testing.T) {
	tests := []struct {
		name      string
		event     hc.Event
		wantNotes int
		wantTitle string
	}{
		{
			name:      "normal finished",
			event:     finishedEvent("t1", "exited", ptr(0)),
			wantNotes: 0,
		},
		{
			name:      "removed",
			event:     removedEvent("t1"),
			wantNotes: 0,
		},
		{
			name:      "lost",
			event:     lostEvent("t1", "holder_lost"),
			wantNotes: 1,
			wantTitle: "失联",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := blockedAuthConfig(10)
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

			mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
			mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
			clock.Advance(5 * time.Second)
			mustHandle(t, engine, eventMessage(test.event))
			clock.Advance(20 * time.Second)

			notes := notifier.snapshot()
			if len(notes) != test.wantNotes {
				t.Fatalf("notifications after %s = %d, want %d", test.name, len(notes), test.wantNotes)
			}
			if test.wantTitle != "" && !strings.Contains(notes[0].Title, test.wantTitle) {
				t.Fatalf("notification title = %q, want %q", notes[0].Title, test.wantTitle)
			}
		})
	}
}

func TestBlockedAuthConfirmationCancelsWhenBlockedKindChanges(t *testing.T) {
	cfg := blockedAuthConfig(10)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
	clock.Advance(5 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许访问吗？"))))

	notes := notifier.snapshot()
	if len(notes) != 1 || !strings.Contains(notes[0].Title, "需要授权") {
		t.Fatalf("permission transition notifications = %+v, want one permission notification", notes)
	}
	clock.Advance(20 * time.Second)
	if got := notifier.count(); got != 1 {
		t.Fatalf("expired auth timer after permission transition produced %d notifications, want 1", got)
	}
}

func TestBlockedAuthConfirmationDisabledSendsImmediately(t *testing.T) {
	cfg := blockedAuthConfig(0)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
	if got := notifier.count(); got != 1 {
		t.Fatalf("notifications with window 0 = %d, want 1", got)
	}
	clock.Advance(time.Minute)
	if got := notifier.count(); got != 1 {
		t.Fatalf("notifications after advance with window 0 = %d, want 1", got)
	}
}

func TestNonAuthBlockedNotificationsRemainImmediate(t *testing.T) {
	cfg := blockedAuthConfig(10)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许访问吗？"))))
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "question", "提问", "选哪一个？"))))
	if got := notifier.count(); got != 2 {
		t.Fatalf("non-auth blocked notifications = %d, want 2", got)
	}
	clock.Advance(time.Minute)
	if got := notifier.count(); got != 2 {
		t.Fatalf("non-auth blocked notifications after advance = %d, want 2", got)
	}
}

func TestBlockedAuthSnapshotSync(t *testing.T) {
	t.Run("same auth preserves original deadline", func(t *testing.T) {
		cfg := blockedAuthConfig(10)
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
		clock.Advance(5 * time.Second)

		terminal := mainWorkingTerminal("t1")
		terminal.Status = blockedAuthStatus("Still signing in")
		mustHandle(t, engine, snapshotMessage(terminal))
		clock.Advance(4 * time.Second)
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications at 9s after snapshot = %d, want 0", got)
		}
		clock.Advance(time.Second)
		if got := notifier.count(); got != 1 {
			t.Fatalf("notifications at original deadline after snapshot = %d, want 1", got)
		}
	})

	t.Run("changed state cancels", func(t *testing.T) {
		cfg := blockedAuthConfig(10)
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
		clock.Advance(5 * time.Second)
		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications after snapshot changed away from auth = %d, want 0", got)
		}
	})

	t.Run("missing terminal cancels", func(t *testing.T) {
		cfg := blockedAuthConfig(10)
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
		clock.Advance(5 * time.Second)
		mustHandle(t, engine, snapshotMessage())
		clock.Advance(20 * time.Second)
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications after terminal disappeared from snapshot = %d, want 0", got)
		}
	})
}

func TestBlockedAuthConfirmationCancelsOnMuteAndClose(t *testing.T) {
	t.Run("mute label", func(t *testing.T) {
		cfg := blockedAuthConfig(10)
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
		mustHandle(t, engine, eventMessage(labelsEvent("t1", map[string]string{LabelNotice: "mute"}, nil)))
		clock.Advance(20 * time.Second)
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications after mute label = %d, want 0", got)
		}
	})

	t.Run("engine close", func(t *testing.T) {
		cfg := blockedAuthConfig(10)
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
		if err := engine.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		clock.Advance(20 * time.Second)
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications after Close = %d, want 0", got)
		}
	})
}
