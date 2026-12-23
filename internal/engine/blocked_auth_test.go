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

func TestBlockedConfirmationRestartsWhenBlockedKindChanges(t *testing.T) {
	cfg := blockedAuthConfig(10)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent("t1", blockedAuthStatus("Sign in required"))))
	clock.Advance(5 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", statusWith("blocked", "permission", "授权", "允许访问吗？"))))
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications immediately after kind change = %d, want 0", got)
	}
	clock.Advance(9 * time.Second)
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications at 9s after kind change = %d, want 0", got)
	}
	clock.Advance(time.Second)
	notes := notifier.snapshot()
	if got := notifier.count(); got != 1 {
		t.Fatalf("notifications at 10s after kind change = %d, want 1", got)
	}
	if !strings.Contains(notes[0].Title, "需要授权") || notes[0].Body != "允许访问吗？" {
		t.Fatalf("permission notification = %+v", notes[0])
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

func TestBlockedConfirmationDelaysAllUserActionKinds(t *testing.T) {
	tests := []struct {
		name      string
		status    *hc.Status
		wantTitle string
		wantBody  string
	}{
		{
			name:      "permission",
			status:    statusWith("blocked", "permission", "授权", "是否信任此文件夹？"),
			wantTitle: "需要授权",
			wantBody:  "是否信任此文件夹？",
		},
		{
			name:      "question",
			status:    statusWith("blocked", "question", "提问", "选哪一个？"),
			wantTitle: "需要回答",
			wantBody:  "选哪一个？",
		},
		{
			name:      "auth",
			status:    blockedAuthStatus("Sign in required"),
			wantTitle: "需要认证",
			wantBody:  "Sign in required",
		},
		{
			name:      "unknown",
			status:    statusWith("blocked", "future-kind", "阻塞", "等待用户选择"),
			wantTitle: "已阻塞",
			wantBody:  "等待用户选择",
		},
		{
			name:      "unspecified",
			status:    statusWith("blocked", "", "阻塞", "等待用户处理"),
			wantTitle: "已阻塞",
			wantBody:  "等待用户处理",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := blockedAuthConfig(10)
			notifier := newFakeNotifier()
			clock := newFakeClock(testBaseTime)
			engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

			mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
			mustHandle(t, engine, eventMessage(statusEvent("t1", test.status)))
			if got := notifier.count(); got != 0 {
				t.Fatalf("notifications immediately = %d, want 0", got)
			}
			clock.Advance(9 * time.Second)
			if got := notifier.count(); got != 0 {
				t.Fatalf("notifications at 9s = %d, want 0", got)
			}
			clock.Advance(time.Second)
			notes := notifier.snapshot()
			if len(notes) != 1 {
				t.Fatalf("notifications at 10s = %d, want 1", len(notes))
			}
			if !strings.Contains(notes[0].Title, test.wantTitle) || notes[0].Body != test.wantBody {
				t.Fatalf("notification = %+v, want title containing %q and body %q", notes[0], test.wantTitle, test.wantBody)
			}
		})
	}
}

func TestBlockedPermissionConfirmationCancelsWhenPromptIsHandled(t *testing.T) {
	cfg := blockedAuthConfig(10)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent(
		"t1",
		statusWith("blocked", "permission", "授权", "是否信任此文件夹？"),
	)))
	clock.Advance(4 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", status("working"))))
	clock.Advance(20 * time.Second)

	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications after prompt was handled = %d, want 0", got)
	}
}

func TestBlockedPermissionDuplicateDoesNotResetDeadline(t *testing.T) {
	cfg := blockedAuthConfig(10)
	notifier := newFakeNotifier()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	mustHandle(t, engine, eventMessage(statusEvent(
		"t1",
		statusWith("blocked", "permission", "授权", "是否信任此文件夹？"),
	)))
	clock.Advance(4 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent(
		"t1",
		statusWith("blocked", "permission", "授权", "仍等待信任确认"),
	)))
	clock.Advance(5 * time.Second)
	if got := notifier.count(); got != 0 {
		t.Fatalf("notifications at 9s after duplicate = %d, want 0", got)
	}
	clock.Advance(time.Second)
	notes := notifier.snapshot()
	if len(notes) != 1 || notes[0].Body != "仍等待信任确认" {
		t.Fatalf("notifications at original deadline = %+v, want latest permission status", notes)
	}
}

func TestBlockedPermissionSnapshotSync(t *testing.T) {
	t.Run("same permission preserves deadline", func(t *testing.T) {
		cfg := blockedAuthConfig(10)
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent(
			"t1",
			statusWith("blocked", "permission", "授权", "是否信任此文件夹？"),
		)))
		clock.Advance(5 * time.Second)

		terminal := mainWorkingTerminal("t1")
		terminal.Status = statusWith("blocked", "permission", "授权", "仍等待信任确认")
		mustHandle(t, engine, snapshotMessage(terminal))
		clock.Advance(4 * time.Second)
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications at 9s after snapshot = %d, want 0", got)
		}
		clock.Advance(time.Second)
		notes := notifier.snapshot()
		if len(notes) != 1 || notes[0].Body != "仍等待信任确认" {
			t.Fatalf("notifications at original deadline = %+v, want latest permission status", notes)
		}
	})

	t.Run("changed blocked kind cancels old timer", func(t *testing.T) {
		cfg := blockedAuthConfig(10)
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		mustHandle(t, engine, eventMessage(statusEvent(
			"t1",
			statusWith("blocked", "permission", "授权", "是否信任此文件夹？"),
		)))
		clock.Advance(5 * time.Second)

		terminal := mainWorkingTerminal("t1")
		terminal.Status = statusWith("blocked", "question", "提问", "选哪一个？")
		mustHandle(t, engine, snapshotMessage(terminal))
		clock.Advance(20 * time.Second)
		if got := notifier.count(); got != 0 {
			t.Fatalf("notifications after blocked kind changed in snapshot = %d, want 0", got)
		}
	})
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
