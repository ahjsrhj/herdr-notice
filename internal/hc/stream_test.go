package hc

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func discardStreamLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func waitStreamMessage(t *testing.T, ch <-chan StreamMessage, timeout time.Duration, match func(StreamMessage) bool) StreamMessage {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case msg := <-ch:
			if match(msg) {
				return msg
			}
		case <-timer.C:
			t.Fatal("timed out waiting for stream message")
		}
	}
}

func waitRunDone(t *testing.T, done <-chan error, timeout time.Duration) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		t.Fatal("timed out waiting for EventStream.Run to return")
		return nil
	}
}

func TestEventStreamReconnectsAfterExit(t *testing.T) {
	factory, dir := newHelperCommandFactory(t, "events-reconnect")
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 2 * time.Second,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan StreamMessage, 32)
	done := make(chan error, 1)
	go func() {
		done <- stream.Run(ctx, func(msg StreamMessage) error {
			ch <- msg
			return nil
		})
	}()

	first := waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	if first.Snapshot == nil || first.Snapshot.Seq != 100 || len(first.Snapshot.Terminals) != 1 {
		t.Fatalf("first snapshot = %+v", first.Snapshot)
	}
	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageEvent && msg.Event.Type == EventTitle
	})
	second := waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	if second.Snapshot == nil || second.Snapshot.Seq != 100 {
		t.Fatalf("second snapshot = %+v", second.Snapshot)
	}
	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageEvent && msg.Event.Type == EventStatus
	})

	if got := helperRunCount(dir); got != 2 {
		t.Fatalf("helper runs = %d, want 2", got)
	}
	cancel()
	if err := waitRunDone(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestEventStreamMissedTriggersResync(t *testing.T) {
	factory, dir := newHelperCommandFactory(t, "events-missed")
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 2 * time.Second,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan StreamMessage, 32)
	done := make(chan error, 1)
	go func() {
		done <- stream.Run(ctx, func(msg StreamMessage) error {
			ch <- msg
			return nil
		})
	}()

	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageEvent && msg.Event.Type == EventTitle
	})
	missed := waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageMissed
	})
	if missed.Snapshot == nil || missed.Snapshot.Seq != 103 {
		t.Fatalf("missed snapshot = %+v", missed.Snapshot)
	}
	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageEvent && msg.Event.Type == EventStatus
	})

	if got := helperRunCount(dir); got != 2 {
		t.Fatalf("helper runs = %d, want 2", got)
	}
	cancel()
	if err := waitRunDone(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestEventStreamHeartbeatKeepsConnectionAlive(t *testing.T) {
	factory, dir := newHelperCommandFactory(t, "events-heartbeat")
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 80 * time.Millisecond,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan StreamMessage, 128)
	done := make(chan error, 1)
	go func() {
		done <- stream.Run(ctx, func(msg StreamMessage) error {
			ch <- msg
			return nil
		})
	}()

	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	for i := 0; i < 3; i++ {
		hb := waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
			return msg.Kind == MessageHeartbeat
		})
		if hb.HeartbeatSeq != 200 {
			t.Fatalf("heartbeat seq = %d, want 200", hb.HeartbeatSeq)
		}
	}
	time.Sleep(150 * time.Millisecond)
	if got := helperRunCount(dir); got != 1 {
		t.Fatalf("helper runs = %d, want 1 (heartbeat should keep connection alive)", got)
	}
	cancel()
	if err := waitRunDone(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestEventStreamHeartbeatTimeoutReconnects(t *testing.T) {
	factory, dir := newHelperCommandFactory(t, "events-silent")
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 40 * time.Millisecond,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     10 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan StreamMessage, 32)
	done := make(chan error, 1)
	go func() {
		done <- stream.Run(ctx, func(msg StreamMessage) error {
			ch <- msg
			return nil
		})
	}()

	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	if got := helperRunCount(dir); got < 2 {
		t.Fatalf("helper runs = %d, want at least 2", got)
	}
	cancel()
	if err := waitRunDone(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestEventStreamInvalidFirstLineReconnects(t *testing.T) {
	factory, dir := newHelperCommandFactory(t, "events-invalid-first")
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 2 * time.Second,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan StreamMessage, 32)
	done := make(chan error, 1)
	go func() {
		done <- stream.Run(ctx, func(msg StreamMessage) error {
			ch <- msg
			return nil
		})
	}()

	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageEvent && msg.Event.Type == EventTitle
	})
	if got := helperRunCount(dir); got != 2 {
		t.Fatalf("helper runs = %d, want 2", got)
	}
	cancel()
	if err := waitRunDone(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestEventStreamBackoffSequence(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "events-backoff")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var (
		mu     sync.Mutex
		delays []time.Duration
	)
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 2 * time.Second,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			delays = append(delays, d)
			n := len(delays)
			mu.Unlock()
			if n == 4 {
				cancel()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	err = stream.Run(ctx, func(StreamMessage) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	mu.Lock()
	got := append([]time.Duration(nil), delays...)
	mu.Unlock()
	want := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond}
	if len(got) != len(want) {
		t.Fatalf("delays = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("delays = %v, want %v", got, want)
		}
	}
}

func TestEventStreamBackoffCurve(t *testing.T) {
	stream, err := NewEventStream(StreamOptions{
		ReconnectInitial: time.Second,
		ReconnectMax:     30 * time.Second,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{
		time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}
	for i, wantDelay := range want {
		if got := stream.backoff(i); got != wantDelay {
			t.Errorf("backoff(%d) = %v, want %v", i, got, wantDelay)
		}
	}
}

func TestEventStreamNoBackoff(t *testing.T) {
	stream, err := NewEventStream(StreamOptions{
		NoBackoff: true,
		Logger:    discardStreamLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := stream.backoff(3); got != 0 {
		t.Fatalf("backoff with NoBackoff = %v, want 0", got)
	}
}

func TestEventStreamStableRunResetsBackoff(t *testing.T) {
	factory, _ := newHelperCommandFactory(t, "events-stable")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var (
		mu     sync.Mutex
		delays []time.Duration
	)
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 2 * time.Second,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      10 * time.Millisecond,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			delays = append(delays, d)
			n := len(delays)
			mu.Unlock()
			if n == 2 {
				cancel()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	err = stream.Run(ctx, func(StreamMessage) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	mu.Lock()
	got := append([]time.Duration(nil), delays...)
	mu.Unlock()
	want := []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("delays = %v, want %v (backoff should reset after stable run)", got, want)
	}
}

func TestEventStreamContextCancelCleansChild(t *testing.T) {
	factory, dir := newHelperCommandFactory(t, "events-ctx-cancel")
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join("testdata", "hc"),
		HeartbeatTimeout: 2 * time.Second,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
		CommandContext:   factory,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan StreamMessage, 8)
	done := make(chan error, 1)
	go func() {
		done <- stream.Run(ctx, func(msg StreamMessage) error {
			ch <- msg
			return nil
		})
	}()

	waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	pid := helperPID(dir)
	if pid <= 0 {
		t.Fatal("helper did not write pid")
	}
	start := time.Now()
	cancel()
	if err := waitRunDone(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("cancellation took %v, want < 500ms", elapsed)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for testProcessAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if testProcessAlive(pid) {
		t.Fatalf("helper process %d still alive after Run returned", pid)
	}
	if got := helperRunCount(dir); got != 1 {
		t.Fatalf("helper runs = %d, want 1", got)
	}
}

func TestEventStreamMissingBinaryIsFatal(t *testing.T) {
	stream, err := NewEventStream(StreamOptions{
		Binary:           filepath.Join(t.TempDir(), "missing-hc"),
		HeartbeatTimeout: time.Second,
		Logger:           discardStreamLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	err = stream.Run(context.Background(), func(StreamMessage) error { return nil })
	if err == nil {
		t.Fatal("Run() error = nil")
	}
	if !errors.Is(err, exec.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Run() error = %v, want exec.ErrNotFound or os.ErrNotExist", err)
	}
}

func TestEventStreamFallsBackWhenPATHMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script helper is Unix-only")
	}
	home := t.TempDir()
	script := filepath.Join(home, ".local", "bin", "hc")
	content := `#!/bin/sh
printf '%s\n' '{"seq":1,"terminals":[]}'
exec cat >/dev/null
`
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)

	stream, err := NewEventStream(StreamOptions{
		Binary:           "hc",
		HeartbeatTimeout: 2 * time.Second,
		ReconnectInitial: 5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		StableAfter:      time.Hour,
		NoJitter:         true,
		Logger:           discardStreamLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan StreamMessage, 8)
	done := make(chan error, 1)
	go func() {
		done <- stream.Run(ctx, func(msg StreamMessage) error {
			ch <- msg
			return nil
		})
	}()

	snapshot := waitStreamMessage(t, ch, time.Second, func(msg StreamMessage) bool {
		return msg.Kind == MessageSnapshot
	})
	if snapshot.Snapshot == nil || snapshot.Snapshot.Seq != 1 {
		t.Fatalf("snapshot = %+v", snapshot.Snapshot)
	}
	cancel()
	if err := waitRunDone(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestReadLineLimited(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("short\r\n" + strings.Repeat("x", 20) + "\n"))
	line, err := readLineLimited(reader, 10)
	if err != nil || string(line) != "short" {
		t.Fatalf("first line = %q, err = %v", line, err)
	}
	if _, err := readLineLimited(reader, 10); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("second line error = %v, want ErrLineTooLong", err)
	}

	reader = bufio.NewReader(strings.NewReader("partial"))
	line, err = readLineLimited(reader, 10)
	if err != nil || string(line) != "partial" {
		t.Fatalf("partial line = %q, err = %v", line, err)
	}
	if _, err := readLineLimited(reader, 10); !errors.Is(err, io.EOF) {
		t.Fatalf("EOF error = %v, want io.EOF", err)
	}
}
