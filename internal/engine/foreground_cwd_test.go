package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/hc"
)

const (
	initialProjectCwd = "/Users/rhj/Works/Access/v3/vtn-int-h5"
	activeProjectCwd  = "/Users/rhj/Works/Access/v3/vtn-mpa-v3"
)

func foregroundRecord(cwd string) *hc.Foreground {
	return &hc.Foreground{
		Argv: []string{"agy"},
		Cwd:  cwd,
		Name: "agy",
		Pid:  4242,
	}
}

func firstSubtitlePart(subtitle string) string {
	first, _, _ := strings.Cut(subtitle, " · ")
	return first
}

func singleNotificationSubtitle(t *testing.T, notifier *fakeNotifier) string {
	t.Helper()
	notes := notifier.snapshot()
	if len(notes) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(notes), notes)
	}
	return notes[0].Subtitle
}

func TestNotificationSubtitleUsesForegroundCwd(t *testing.T) {
	t.Run("foreground event after snapshot", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		terminal := mainWorkingTerminal("t10d")
		terminal.Cwd = initialProjectCwd
		mustHandle(t, engine, snapshotMessage(terminal))
		mustHandle(t, engine, eventMessage(hc.Event{
			Type:     hc.EventForeground,
			Terminal: "t10d",
			Data:     hc.EventData{Foreground: foregroundRecord(activeProjectCwd)},
		}))

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t10d", status("done"))))
		if got := firstSubtitlePart(singleNotificationSubtitle(t, notifier)); got != "vtn-mpa-v3" {
			t.Fatalf("subtitle project = %q, want vtn-mpa-v3", got)
		}
	})

	t.Run("snapshot foreground overrides terminal cwd", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		terminal := mainWorkingTerminal("t10d")
		terminal.Cwd = initialProjectCwd
		terminal.Foreground = foregroundRecord(activeProjectCwd)
		mustHandle(t, engine, snapshotMessage(terminal))

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t10d", status("done"))))
		if got := firstSubtitlePart(singleNotificationSubtitle(t, notifier)); got != "vtn-mpa-v3" {
			t.Fatalf("subtitle project = %q, want vtn-mpa-v3", got)
		}
	})

	t.Run("labels record foreground updates cwd", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		terminal := mainWorkingTerminal("t10d")
		terminal.Cwd = initialProjectCwd
		mustHandle(t, engine, snapshotMessage(terminal))

		record := terminal
		record.Foreground = foregroundRecord(activeProjectCwd)
		mustHandle(t, engine, eventMessage(labelsEvent("t10d", nil, &record)))

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t10d", status("done"))))
		if got := firstSubtitlePart(singleNotificationSubtitle(t, notifier)); got != "vtn-mpa-v3" {
			t.Fatalf("subtitle project = %q, want vtn-mpa-v3", got)
		}
	})

	t.Run("nil foreground before finished preserves cwd", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		terminal := mainWorkingTerminal("t10d")
		terminal.Cwd = initialProjectCwd
		terminal.Foreground = foregroundRecord(activeProjectCwd)
		mustHandle(t, engine, snapshotMessage(terminal))

		record := terminal
		record.Foreground = nil
		record.State = "live"
		mustHandle(t, engine, eventMessage(labelsEvent("t10d", nil, &record)))

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(finishedEvent("t10d", "exited", ptr(0))))
		if got := firstSubtitlePart(singleNotificationSubtitle(t, notifier)); got != "vtn-mpa-v3" {
			t.Fatalf("subtitle project = %q, want vtn-mpa-v3", got)
		}
	})

	t.Run("missed snapshot with nil foreground preserves cwd", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		terminal := mainWorkingTerminal("t10d")
		terminal.CreatedMS = 1234
		terminal.Cwd = initialProjectCwd
		terminal.Foreground = foregroundRecord(activeProjectCwd)
		mustHandle(t, engine, snapshotMessage(terminal))

		rebuilt := mainWorkingTerminal("t10d")
		rebuilt.CreatedMS = terminal.CreatedMS
		rebuilt.Cwd = initialProjectCwd
		mustHandle(t, engine, missedMessage(rebuilt))

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t10d", status("done"))))
		if got := firstSubtitlePart(singleNotificationSubtitle(t, notifier)); got != "vtn-mpa-v3" {
			t.Fatalf("subtitle project = %q, want vtn-mpa-v3", got)
		}
	})

	t.Run("labels where fallback", func(t *testing.T) {
		cfg := testConfig()
		notifier := newFakeNotifier()
		clock := newFakeClock(testBaseTime)
		engine := mustNewEngine(t, cfg, Options{Notifier: notifier, Clock: clock})

		terminal := mainWorkingTerminal("t10d")
		terminal.Cwd = ""
		terminal.Labels = map[string]string{"where": "vtn-mpa-v3 / 1"}
		mustHandle(t, engine, snapshotMessage(terminal))

		clock.Advance(20 * time.Second)
		mustHandle(t, engine, eventMessage(statusEvent("t10d", status("done"))))
		if got := firstSubtitlePart(singleNotificationSubtitle(t, notifier)); got != "vtn-mpa-v3" {
			t.Fatalf("subtitle project = %q, want vtn-mpa-v3", got)
		}
	})
}
