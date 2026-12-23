package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/engine"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/notifier/cooldown"
)

type recordingNotifier struct {
	mu        sync.Mutex
	enqueued  []bark.Notification
	notified  []bark.Notification
	shutdowns int
}

func (r *recordingNotifier) Enqueue(n bark.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enqueued = append(r.enqueued, n)
	return nil
}

func (r *recordingNotifier) Notify(_ context.Context, n bark.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notified = append(r.notified, n)
	return nil
}

func (r *recordingNotifier) Shutdown(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shutdowns++
	return nil
}

func (r *recordingNotifier) counts() (enqueued, notified, shutdowns int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.enqueued), len(r.notified), r.shutdowns
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNewEngineNotifierCooldownDisabledPassesThrough(t *testing.T) {
	cfg := testConfig("https://api.day.app", "key")
	cfg.Notification.CooldownSeconds = 0
	next := &recordingNotifier{}
	got, err := newEngineNotifier(cfg, next, func() (string, error) { return "test-host", nil }, testLogger())
	if err != nil {
		t.Fatalf("newEngineNotifier() error = %v", err)
	}
	if got != engine.Notifier(next) {
		t.Fatalf("newEngineNotifier() = %T, want pass-through", got)
	}
}

func TestNewEngineNotifierWrapsAndBuffers(t *testing.T) {
	cfg := testConfig("https://api.day.app", "key")
	cfg.Notification.CooldownSeconds = 60
	next := &recordingNotifier{}
	got, err := newEngineNotifier(cfg, next, func() (string, error) { return "test-host", nil }, testLogger())
	if err != nil {
		t.Fatalf("newEngineNotifier() error = %v", err)
	}
	if _, ok := got.(*cooldown.Notifier); !ok {
		t.Fatalf("newEngineNotifier() = %T, want *cooldown.Notifier", got)
	}
	for i := 0; i < 2; i++ {
		n := testNotification("done", cfg, func() (string, error) { return "test-host", nil })
		n.Audit = &bark.NotificationAudit{Machine: "devbox", Timestamp: time.Now()}
		if err := got.Enqueue(n); err != nil {
			t.Fatalf("Enqueue() error = %v", err)
		}
	}
	enqueued, _, _ := next.counts()
	if enqueued != 1 {
		t.Fatalf("downstream enqueued = %d, want 1 (second buffered)", enqueued)
	}
}

func TestNewEngineNotifierRejectsNegativeCooldown(t *testing.T) {
	cfg := testConfig("https://api.day.app", "key")
	cfg.Notification.CooldownSeconds = -1
	if _, err := newEngineNotifier(cfg, &recordingNotifier{}, nil, testLogger()); err == nil {
		t.Fatal("newEngineNotifier() error = nil, want negative cooldown error")
	}
}

func TestDefaultMachineName(t *testing.T) {
	cfg := config.Config{}
	if got := defaultMachineName(cfg, func() (string, error) { return " host-1 ", nil }); got != "host-1" {
		t.Fatalf("defaultMachineName() = %q, want host-1", got)
	}
	cfg.MachineName = "configured"
	if got := defaultMachineName(cfg, func() (string, error) { return "host-1", nil }); got != "configured" {
		t.Fatalf("defaultMachineName() = %q, want configured", got)
	}
	if got := effectiveDeviceName(config.Config{}, nil); got != engine.UnknownHost {
		t.Fatalf("effectiveDeviceName() = %q, want %q", got, engine.UnknownHost)
	}
}

func TestRunMountsCooldownNotifier(t *testing.T) {
	for _, cooldownSeconds := range []int{0, 60} {
		t.Run(fmt.Sprintf("cooldown=%d", cooldownSeconds), func(t *testing.T) {
			cfg := testConfig("https://api.day.app", "run-secret")
			cfg.Notification.CooldownSeconds = cooldownSeconds
			configPath := saveTestConfig(t, cfg)
			cli := newTestCLI(t)
			next := &recordingNotifier{}
			recorder := &callRecorder{}
			fakeEngine := &fakeRuntimeEngine{
				started:  make(chan struct{}),
				recorder: recorder,
			}
			var gotOptions engine.Options
			cli.app.NewNotifier = func(config.Config, *slog.Logger) (notifier, error) {
				return next, nil
			}
			cli.app.NewEngine = func(opts engine.Options) (runtimeEngine, error) {
				gotOptions = opts
				return fakeEngine, nil
			}
			signalCtx, cancelSignal := context.WithCancel(context.Background())
			cli.app.SignalContext = func(context.Context) (context.Context, context.CancelFunc) {
				return signalCtx, func() {}
			}

			errCh := make(chan error, 1)
			go func() {
				errCh <- cli.app.Run([]string{"run", "--config", configPath})
			}()
			select {
			case <-fakeEngine.started:
			case <-time.After(2 * time.Second):
				t.Fatal("run did not start engine")
			}
			cancelSignal()
			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("run error = %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("run did not stop")
			}

			if gotOptions.Notifier == nil {
				t.Fatal("engine Notifier = nil")
			}
			if cooldownSeconds == 0 {
				if gotOptions.Notifier != engine.Notifier(next) {
					t.Fatalf("engine Notifier = %T, want pass-through at cooldown 0", gotOptions.Notifier)
				}
				return
			}
			if gotOptions.Notifier == engine.Notifier(next) {
				t.Fatal("engine Notifier is not wrapped by cooldown")
			}
			if _, ok := gotOptions.Notifier.(*cooldown.Notifier); !ok {
				t.Fatalf("engine Notifier = %T, want *cooldown.Notifier", gotOptions.Notifier)
			}
		})
	}
}

func TestTestCommandBypassesCooldown(t *testing.T) {
	cfg := testConfig("https://api.day.app", "test-secret")
	cfg.Notification.CooldownSeconds = 60
	configPath := saveTestConfig(t, cfg)
	cli := newTestCLI(t)
	next := &recordingNotifier{}
	cli.app.NewNotifier = func(config.Config, *slog.Logger) (notifier, error) {
		return next, nil
	}

	if err := cli.app.Run([]string{"test", "--config", configPath, "--kind", "all"}); err != nil {
		t.Fatalf("test command error = %v", err)
	}
	enqueued, notified, shutdowns := next.counts()
	if notified != 2 {
		t.Fatalf("Notify calls = %d, want 2 (cooldown bypassed)", notified)
	}
	if enqueued != 0 {
		t.Fatalf("Enqueue calls = %d, want 0", enqueued)
	}
	if shutdowns != 1 {
		t.Fatalf("Shutdown calls = %d, want 1", shutdowns)
	}
}
