package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/service"
)

type testCLI struct {
	app    *App
	stdout bytes.Buffer
	stderr bytes.Buffer
}

func newTestCLI(t *testing.T) *testCLI {
	t.Helper()
	cli := &testCLI{app: NewApp()}
	cli.app.Stdin = strings.NewReader("")
	cli.app.Stdout = &cli.stdout
	cli.app.Stderr = &cli.stderr
	cli.app.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	cli.app.Hostname = func() (string, error) { return "test-host", nil }
	cli.app.Executable = func() (string, error) {
		return "/opt/herdr-notice/bin/herdr-notice", nil
	}
	cli.app.EvalSymlinks = func(path string) (string, error) {
		return path, nil
	}
	cli.app.StatusTimeout = time.Second
	return cli
}

func testConfig(server, key string) config.Config {
	cfg := config.DefaultConfig()
	cfg.MachineName = "devbox"
	cfg.Delivery.TimeoutSeconds = 2
	cfg.Delivery.MaxAttempts = 1
	cfg.Delivery.InitialBackoffSeconds = 0
	cfg.Delivery.MaxBackoffSeconds = 0
	cfg.Bark.Endpoints = []config.BarkEndpoint{
		{
			Name:      "primary",
			Server:    server,
			DeviceKey: key,
			Enabled:   true,
		},
	}
	return cfg
}

func saveTestConfig(t *testing.T, cfg config.Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := config.Save(path, cfg); err != nil {
		t.Fatalf("config.Save() error = %v", err)
	}
	return path
}

type capturedRequest struct {
	Method  string
	Path    string
	Payload map[string]any
}

type barkCapture struct {
	mu       sync.Mutex
	requests []capturedRequest
}

func newBarkServer(t *testing.T) (*httptest.Server, *barkCapture) {
	t.Helper()
	capture := &barkCapture{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		capture.mu.Lock()
		capture.requests = append(capture.requests, capturedRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			Payload: payload,
		})
		capture.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"message":"success"}`)
	}))
	t.Cleanup(server.Close)
	return server, capture
}

func (c *barkCapture) snapshot() []capturedRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]capturedRequest, len(c.requests))
	copy(out, c.requests)
	return out
}

type fakeServiceManager struct {
	mu        sync.Mutex
	calls     []string
	status    service.ServiceStatus
	actionErr error
	statusErr error
}

func (f *fakeServiceManager) record(name string) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
}

func (f *fakeServiceManager) Install(context.Context) error {
	f.record("install")
	return f.actionErr
}

func (f *fakeServiceManager) Uninstall(context.Context) error {
	f.record("uninstall")
	return f.actionErr
}

func (f *fakeServiceManager) Start(context.Context) error {
	f.record("start")
	return f.actionErr
}

func (f *fakeServiceManager) Stop(context.Context) error {
	f.record("stop")
	return f.actionErr
}

func (f *fakeServiceManager) Restart(context.Context) error {
	f.record("restart")
	return f.actionErr
}

func (f *fakeServiceManager) Status(context.Context) (service.ServiceStatus, error) {
	f.record("status")
	return f.status, f.statusErr
}

func (f *fakeServiceManager) Platform() service.Platform {
	return f.status.Platform
}

func (f *fakeServiceManager) callNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	copy(out, f.calls)
	return out
}

type callRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *callRecorder) add(call string) {
	r.mu.Lock()
	r.calls = append(r.calls, call)
	r.mu.Unlock()
}

func (r *callRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.calls))
	copy(out, r.calls)
	return out
}

type fakeNotifier struct {
	recorder *callRecorder
}

func (f *fakeNotifier) Enqueue(bark.Notification) error {
	return nil
}

func (f *fakeNotifier) Notify(context.Context, bark.Notification) error {
	return nil
}

func (f *fakeNotifier) Shutdown(context.Context) error {
	f.recorder.add("notifier-shutdown")
	return nil
}

type fakeRuntimeEngine struct {
	started  chan struct{}
	once     sync.Once
	recorder *callRecorder
}

func (f *fakeRuntimeEngine) Run(ctx context.Context) error {
	f.once.Do(func() { close(f.started) })
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeRuntimeEngine) Close() error {
	f.recorder.add("engine-close")
	return nil
}

func ptr[T any](value T) *T {
	return &value
}
