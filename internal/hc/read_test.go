package hc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestReadScreenSummaryWithOptions(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "read-ok")
	got, err := ReadScreenSummaryWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 15, ReadOptions{
		CommandContext: factory,
	})
	if err != nil {
		t.Fatalf("ReadScreenSummaryWithOptions() error = %v", err)
	}
	want := "first line\nsecond line\nthird line"
	if got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}

	factory, _ = newHelperCommandFactory(t, "read-empty")
	got, err = ReadScreenSummaryWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 0, ReadOptions{
		CommandContext: factory,
	})
	if err != nil {
		t.Fatalf("empty read error = %v", err)
	}
	if got != "" {
		t.Fatalf("empty read summary = %q, want empty", got)
	}
}

func TestReadScreenSnapshotWithOptionsPreservesFullScreen(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "read-snapshot")
	got, err := ReadScreenSnapshotWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 15, ReadOptions{
		CommandContext: factory,
	})
	if err != nil {
		t.Fatalf("ReadScreenSnapshotWithOptions() error = %v", err)
	}
	want := "header one\nheader two\nmiddle " + strings.Repeat("x", 300) +
		"\nline four\nstatus: working\n> input"
	if got != want {
		t.Fatalf("snapshot = %q, want %q", got, want)
	}
	if len([]rune(got)) <= DefaultSummaryMaxChars {
		t.Fatalf("snapshot length = %d, want > %d", len([]rune(got)), DefaultSummaryMaxChars)
	}

	factory, _ = newHelperCommandFactory(t, "read-snapshot")
	summary, err := ReadScreenSummaryWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 15, ReadOptions{
		CommandContext: factory,
	})
	if err != nil {
		t.Fatalf("ReadScreenSummaryWithOptions() error = %v", err)
	}
	if wantSummary := "line four\nstatus: working\n> input"; summary != wantSummary {
		t.Fatalf("summary = %q, want %q", summary, wantSummary)
	}
}

func TestNormalizeScreenSnapshot(t *testing.T) {
	input := "\x1b[31mred\x1b[0m  \r\n" +
		"  indented\t \r" +
		"line two   \n\n" +
		strings.Repeat("y", 300) + "   "
	want := "red\n  indented\nline two\n\n" + strings.Repeat("y", 300)
	if got := NormalizeScreenSnapshot(input); got != want {
		t.Fatalf("NormalizeScreenSnapshot() = %q, want %q", got, want)
	}
}

func TestReadScreenSummaryErrors(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "read-error")
	_, err := ReadScreenSummaryWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 15, ReadOptions{
		CommandContext: factory,
	})
	if err == nil {
		t.Fatal("ReadScreenSummaryWithOptions() error = nil")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error %q does not include sanitized stderr", err)
	}
	if strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("error %q leaked escape sequence", err)
	}
}

func TestReadScreenSummaryTerminalNotFound(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "read-not-found")
	_, err := ReadScreenSummaryWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 15, ReadOptions{
		CommandContext: factory,
	})
	if !errors.Is(err, ErrTerminalNotFound) {
		t.Fatalf("error = %v, want ErrTerminalNotFound", err)
	}
	if !IsTerminalNotFound(err) {
		t.Fatalf("IsTerminalNotFound(%v) = false, want true", err)
	}
	if IsTerminalNotFound(errors.New("temporary hc read failure")) {
		t.Fatal("temporary read failure classified as terminal not found")
	}
}

func TestReadScreenSnapshotTerminalNotFound(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "read-not-found")
	_, err := ReadScreenSnapshotWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 15, ReadOptions{
		CommandContext: factory,
	})
	if !errors.Is(err, ErrTerminalNotFound) {
		t.Fatalf("error = %v, want ErrTerminalNotFound", err)
	}
}

func TestReadScreenSummaryTimeout(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "read-sleep")
	start := time.Now()
	_, err := ReadScreenSummaryWithOptions(context.Background(), filepath.Join("testdata", "hc"), "t7", 15, ReadOptions{
		Timeout:        50 * time.Millisecond,
		CommandContext: factory,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("timeout took %v, want < 500ms", elapsed)
	}
}

func TestReadScreenSummaryExactSignature(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script helper is Unix-only")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "hc")
	content := `#!/bin/sh
if [ "$1" = "read" ] && [ "$2" = "t7" ] && [ "$3" = "--lines" ] && [ "$4" = "15" ]; then
  printf '\033[31mred line\033[0m\n\nlast line\n'
  exit 0
fi
exit 9
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ReadScreenSummary(context.Background(), script, "t7", 15)
	if err != nil {
		t.Fatalf("ReadScreenSummary() error = %v", err)
	}
	if got != "red line\nlast line" {
		t.Fatalf("ReadScreenSummary() = %q", got)
	}
}

func TestReadScreenSummaryFallsBackWhenPATHMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script helper is Unix-only")
	}
	home := t.TempDir()
	script := filepath.Join(home, ".local", "bin", "hc")
	content := `#!/bin/sh
if [ "$1" = "read" ] && [ "$2" = "t7" ] && [ "$3" = "--lines" ] && [ "$4" = "15" ]; then
  printf 'resolved from home\n'
  exit 0
fi
exit 9
`
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)

	got, err := ReadScreenSummary(context.Background(), "", "t7", 15)
	if err != nil {
		t.Fatalf("ReadScreenSummary() error = %v", err)
	}
	if got != "resolved from home" {
		t.Fatalf("ReadScreenSummary() = %q, want resolved from home", got)
	}
}
