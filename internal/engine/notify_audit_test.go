package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

func TestNotificationAuditCarriesUntruncatedMachineAndTimestamp(t *testing.T) {
	cfg := testConfig()
	longMachine := strings.Repeat("机", 90)
	cfg.MachineName = longMachine
	clock := newFakeClock(testBaseTime)
	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{
		Notifier: notifier,
		Clock:    clock,
	})

	mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
	clock.Advance(20 * time.Second)
	mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))

	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("notifications = %d, want 1", len(notes))
	}
	n := notes[0]
	if n.Audit == nil {
		t.Fatal("Audit = nil")
	}
	if n.Audit.Machine != longMachine {
		t.Fatalf("Audit.Machine = %q, want untruncated %q", n.Audit.Machine, longMachine)
	}
	if len([]rune(n.Audit.Machine)) != 90 {
		t.Fatalf("Audit.Machine runes = %d, want 90", len([]rune(n.Audit.Machine)))
	}
	wantTime := testBaseTime.Add(20 * time.Second)
	if !n.Audit.Timestamp.Equal(wantTime) {
		t.Fatalf("Audit.Timestamp = %s, want %s", n.Audit.Timestamp, wantTime)
	}
	if n.Audit.Terminal != "t1" {
		t.Fatalf("Audit.Terminal = %q, want t1", n.Audit.Terminal)
	}
	if len([]rune(n.Title)) > 100 {
		t.Fatalf("Title runes = %d, want <= 100", len([]rune(n.Title)))
	}
}

func TestNotificationAuditMachineForRemoteAndFallback(t *testing.T) {
	t.Run("remote prefix", func(t *testing.T) {
		cfg := testConfig()
		cfg.Scope = config.ScopeAll
		clock := newFakeClock(testBaseTime)
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("box/t7")))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("box/t7", status("done"))))

		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("notifications = %d, want 1", len(notes))
		}
		if notes[0].Audit == nil || notes[0].Audit.Machine != "box" {
			t.Fatalf("Audit = %+v, want Machine box", notes[0].Audit)
		}
	})

	t.Run("unknown host fallback", func(t *testing.T) {
		cfg := testConfig()
		cfg.MachineName = ""
		clock := newFakeClock(testBaseTime)
		notifier := newFakeNotifier()
		engine := mustNewEngine(t, cfg, Options{
			Notifier: notifier,
			Clock:    clock,
			Hostname: func() (string, error) { return "", nil },
		})

		mustHandle(t, engine, snapshotMessage(mainWorkingTerminal("t1")))
		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t1", status("done"))))

		notes := notifier.snapshot()
		if len(notes) != 1 {
			t.Fatalf("notifications = %d, want 1", len(notes))
		}
		if notes[0].Audit == nil || notes[0].Audit.Machine != UnknownHost {
			t.Fatalf("Audit = %+v, want Machine %q", notes[0].Audit, UnknownHost)
		}
	})

	t.Run("empty terminal machine falls back to local host", func(t *testing.T) {
		engine := &Engine{localHost: "devbox"}
		if got := engine.notificationMachine(&trackedTerminal{machine: ""}); got != "devbox" {
			t.Fatalf("notificationMachine() = %q, want devbox", got)
		}
		engine.localHost = ""
		if got := engine.notificationMachine(&trackedTerminal{machine: ""}); got != UnknownHost {
			t.Fatalf("notificationMachine() = %q, want %q", got, UnknownHost)
		}
	})
}

func TestAllNotificationKindsFillAuditMachineAndTimestamp(t *testing.T) {
	cfg := testConfig()
	clock := newFakeClock(testBaseTime)
	engine := mustNewEngine(t, cfg, Options{Clock: clock})

	kinds := []notificationKind{
		kindMainDone,
		kindMainIdle,
		kindBlocked,
		kindError,
		kindAbnormalExit,
		kindLost,
		kindStuck,
		kindShellDone,
	}
	terminal := &trackedTerminal{
		key:     "t1",
		machine: "devbox",
		role:    RoleMain,
	}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			candidate := engine.buildCandidate(
				terminal,
				kind,
				&hc.Status{State: "blocked", Kind: ptr("permission")},
				"fallback",
				"message-"+string(kind),
			)
			audit := candidate.notification.Audit
			if audit == nil {
				t.Fatal("Audit = nil")
			}
			if audit.Machine != "devbox" {
				t.Fatalf("Audit.Machine = %q, want devbox", audit.Machine)
			}
			if !audit.Timestamp.Equal(testBaseTime) {
				t.Fatalf("Audit.Timestamp = %s, want %s", audit.Timestamp, testBaseTime)
			}
			if audit.Kind != string(kind) {
				t.Fatalf("Audit.Kind = %q, want %q", audit.Kind, kind)
			}
		})
	}
}

func TestNotificationAuditIsNotSerialized(t *testing.T) {
	n := bark.Notification{
		Title: "title",
		Body:  "body",
		Audit: &bark.NotificationAudit{
			Terminal:  "t1",
			Machine:   "devbox",
			Timestamp: testBaseTime,
		},
	}
	data, err := json.Marshal(n)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	for _, forbidden := range []string{"devbox", "audit", "timestamp"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("marshaled notification leaked %q: %s", forbidden, data)
		}
	}
}
