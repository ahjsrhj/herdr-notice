//go:build !windows

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/hc"
)

func TestStuckScreenProbeUsesRealHCReadFullSnapshot(t *testing.T) {
	screenOne := strings.Join([]string{
		"\x1b[36m╭─ Agent Work ──────────────────────╮\x1b[0m    ",
		"│ Step 1: reading internal/hc/read.go │    ",
		"│ Progress: 10%                        │    ",
		"╰──────────────────────────────────────╯    ",
		"\x1b[2m╭─ Composer ───────────────────────────╮\x1b[0m    ",
		"│ > drafting baseline analysis...      │    ",
		"╰──────────────────────────────────────╯    ",
		"\x1b[2mstatus: running · tokens 120\x1b[0m    ",
		"\x1b[2m> _\x1b[0m    ",
	}, "\r\n") + "   "
	screenTwo := strings.Join([]string{
		"\x1b[36m╭─ Agent Work ──────────────────────╮\x1b[0m    ",
		"│ Step 2: editing internal/hc/read.go  │    ",
		"│ Progress: 20%                        │    ",
		"╰──────────────────────────────────────╯    ",
		"\x1b[2m╭─ Composer ───────────────────────────╮\x1b[0m    ",
		"│ > applying next change...            │    ",
		"╰──────────────────────────────────────╯    ",
		"\x1b[2mstatus: running · tokens 120\x1b[0m    ",
		"\x1b[2m> _\x1b[0m    ",
	}, "\r\n") + "   "

	summaryOne := hc.SummarizeScreen(hc.StripANSI(screenOne), hc.DefaultSummaryMaxLines, hc.DefaultSummaryMaxChars)
	summaryTwo := hc.SummarizeScreen(hc.StripANSI(screenTwo), hc.DefaultSummaryMaxLines, hc.DefaultSummaryMaxChars)
	if summaryOne != summaryTwo {
		t.Fatalf("test screens must share the notification summary:\n%q\n%q", summaryOne, summaryTwo)
	}
	if hc.NormalizeScreenSnapshot(screenOne) == hc.NormalizeScreenSnapshot(screenTwo) {
		t.Fatal("test screens must differ after full-screen normalization")
	}

	dir := t.TempDir()
	screenOnePath := filepath.Join(dir, "screen-one.txt")
	screenTwoPath := filepath.Join(dir, "screen-two.txt")
	counterPath := filepath.Join(dir, "counter")
	scriptPath := filepath.Join(dir, "fake-hc")
	if err := os.WriteFile(screenOnePath, []byte(screenOne), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screenTwoPath, []byte(screenTwo), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1" != "read" ] || [ "$2" != "t1" ] || [ "$3" != "--lines" ] || [ "$4" != "15" ]; then
  echo "unexpected read args: $*" >&2
  exit 9
fi
n=0
if [ -f "$HERDR_NOTICE_TEST_HC_COUNTER" ]; then
  n=$(cat "$HERDR_NOTICE_TEST_HC_COUNTER")
fi
n=$((n + 1))
printf '%s' "$n" > "$HERDR_NOTICE_TEST_HC_COUNTER"
if [ "$n" -eq 1 ]; then
  cat "$HERDR_NOTICE_TEST_HC_SCREEN_ONE"
else
  cat "$HERDR_NOTICE_TEST_HC_SCREEN_TWO"
fi
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_NOTICE_TEST_HC_COUNTER", counterPath)
	t.Setenv("HERDR_NOTICE_TEST_HC_SCREEN_ONE", screenOnePath)
	t.Setenv("HERDR_NOTICE_TEST_HC_SCREEN_TWO", screenTwoPath)

	cfg := testConfig()
	cfg.SubagentStuckTimeoutMinutes = 1
	cfg.StuckCooldownSeconds = 300
	cfg.HC.Binary = scriptPath
	cfg.HC.ReadLines = 15
	cfg.HC.ReadTimeoutSeconds = 2
	clock := newFakeClock(testBaseTime)
	notifier := newFakeNotifier()
	engine := mustNewEngine(t, cfg, Options{
		Notifier:           notifier,
		Clock:              clock,
		ScreenReader:       NewHCScreenReader(cfg),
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
		t.Fatalf("changed-screen notifications = %d, want 0", got)
	}

	state := findSnapshot(t, engine.Snapshot(), "t1")
	if !state.LastActivityAt.Equal(clock.Now()) {
		t.Fatalf("last activity = %v, want %v", state.LastActivityAt, clock.Now())
	}
	if state.Stuck {
		t.Fatal("changing full screen marked terminal as stuck")
	}
	data, err := os.ReadFile(counterPath)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "2" {
		t.Fatalf("hc read calls = %q, want 2", got)
	}
}
