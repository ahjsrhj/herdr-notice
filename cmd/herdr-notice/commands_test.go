package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/engine"
	"github.com/herdr/herdr-notice/internal/service"
)

func TestTestCommandKinds(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCount  int
		wantLevels []string
	}{
		{name: "default all", wantCount: 2, wantLevels: []string{"active", "timeSensitive"}},
		{name: "done", args: []string{"--kind", "done"}, wantCount: 1, wantLevels: []string{"active"}},
		{name: "stuck", args: []string{"--kind", "stuck"}, wantCount: 1, wantLevels: []string{"timeSensitive"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, capture := newBarkServer(t)
			cfg := testConfig(server.URL, "test-command-secret")
			configPath := saveTestConfig(t, cfg)
			cli := newTestCLI(t)
			args := append([]string{"test", "--config", configPath}, tt.args...)
			if err := cli.app.Run(args); err != nil {
				t.Fatalf("test command error = %v\nstdout:\n%s\nstderr:\n%s", err, cli.stdout.String(), cli.stderr.String())
			}

			requests := capture.snapshot()
			if len(requests) != tt.wantCount {
				t.Fatalf("requests = %d, want %d", len(requests), tt.wantCount)
			}
			for i, request := range requests {
				if request.Method != "POST" || request.Path != "/push" {
					t.Fatalf("request[%d] = %s %s, want POST /push", i, request.Method, request.Path)
				}
				if got := request.Payload["device_key"]; got != "test-command-secret" {
					t.Fatalf("request[%d] device_key = %#v", i, got)
				}
				if got := request.Payload["level"]; got != tt.wantLevels[i] {
					t.Fatalf("request[%d] level = %#v, want %q", i, got, tt.wantLevels[i])
				}
				title, _ := request.Payload["title"].(string)
				if !strings.Contains(title, "devbox") {
					t.Fatalf("request[%d] title = %q, want device name", i, title)
				}
			}
			if !strings.Contains(cli.stdout.String(), "已发送测试通知") {
				t.Fatalf("stdout missing success feedback:\n%s", cli.stdout.String())
			}
			if strings.Contains(cli.stdout.String(), "test-command-secret") {
				t.Fatalf("stdout leaked Bark API key:\n%s", cli.stdout.String())
			}
		})
	}
}

func TestServiceSubcommands(t *testing.T) {
	tests := []struct {
		action    string
		wantCalls []string
		wantOut   string
	}{
		{action: "install", wantCalls: []string{"install", "status"}, wantOut: "守护进程已安装并启动"},
		{action: "uninstall", wantCalls: []string{"uninstall", "status"}, wantOut: "守护进程已卸载"},
		{action: "start", wantCalls: []string{"start", "status"}, wantOut: "守护进程已启动"},
		{action: "stop", wantCalls: []string{"stop", "status"}, wantOut: "守护进程已停止"},
		{action: "restart", wantCalls: []string{"restart", "status"}, wantOut: "守护进程已重启"},
		{action: "status", wantCalls: []string{"status"}, wantOut: "运行中: 是"},
	}
	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			cfgPath := saveTestConfig(t, testConfig("https://api.day.app", "service-secret"))
			cli := newTestCLI(t)
			fake := &fakeServiceManager{
				status: service.ServiceStatus{
					Platform:       service.PlatformLinux,
					Installed:      true,
					Enabled:        true,
					Running:        true,
					State:          "running",
					DefinitionPath: "/home/test/.config/systemd/user/herdr-notice.service",
					Hints:          []string{"run: loginctl enable-linger test"},
				},
			}
			var gotOptions service.Options
			cli.app.ServiceFactory = func(opts service.Options) (service.Manager, error) {
				gotOptions = opts
				return fake, nil
			}

			if err := cli.app.Run([]string{"service", tt.action, "--config", cfgPath}); err != nil {
				t.Fatalf("service %s error = %v\nstdout:\n%s\nstderr:\n%s", tt.action, err, cli.stdout.String(), cli.stderr.String())
			}
			if calls := fake.callNames(); !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Fatalf("service calls = %v, want %v", calls, tt.wantCalls)
			}
			if gotOptions.ConfigPath != cfgPath {
				t.Fatalf("ConfigPath = %q, want %q", gotOptions.ConfigPath, cfgPath)
			}
			if gotOptions.BinaryPath != "/opt/herdr-notice/bin/herdr-notice" {
				t.Fatalf("BinaryPath = %q", gotOptions.BinaryPath)
			}
			output := cli.stdout.String()
			if !strings.Contains(output, tt.wantOut) {
				t.Fatalf("stdout missing %q:\n%s", tt.wantOut, output)
			}
			if !strings.Contains(output, "提示: run: loginctl enable-linger test") {
				t.Fatalf("stdout missing service hint:\n%s", output)
			}
		})
	}
}

func TestServiceInstallRequiresValidConfig(t *testing.T) {
	cli := newTestCLI(t)
	missing := filepath.Join(t.TempDir(), "missing.toml")
	err := cli.app.Run([]string{"service", "install", "--config", missing})
	if err == nil {
		t.Fatal("service install error = nil, want missing config error")
	}
	if !strings.Contains(err.Error(), "herdr-notice init") {
		t.Fatalf("error = %q, want init hint", err)
	}
}

func TestVersionCommand(t *testing.T) {
	for _, command := range []string{"version", "--version"} {
		t.Run(command, func(t *testing.T) {
			cli := newTestCLI(t)
			cli.app.Version = "v1.2.3"
			cli.app.Commit = "abc1234"
			cli.app.BuildDate = "2026-12-22T10:00:00Z"
			if err := cli.app.Run([]string{command}); err != nil {
				t.Fatalf("%s error = %v", command, err)
			}
			output := cli.stdout.String()
			for _, want := range []string{
				"version: v1.2.3",
				"commit: abc1234",
				"buildDate: 2026-12-22T10:00:00Z",
				"platform: " + runtime.GOOS + "/" + runtime.GOARCH,
			} {
				if !strings.Contains(output, want) {
					t.Errorf("stdout missing %q:\n%s", want, output)
				}
			}
		})
	}
}

func TestRunGracefulShutdownDrainsInOrder(t *testing.T) {
	cfg := testConfig("https://api.day.app", "run-secret")
	configPath := saveTestConfig(t, cfg)
	cli := newTestCLI(t)
	recorder := &callRecorder{}
	fakeNotifier := &fakeNotifier{recorder: recorder}
	fakeEngine := &fakeRuntimeEngine{
		started:  make(chan struct{}),
		recorder: recorder,
	}
	var gotOptions engine.Options
	cli.app.NewNotifier = func(config.Config, *slog.Logger) (notifier, error) {
		return fakeNotifier, nil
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
			t.Fatalf("run error = %v\nstdout:\n%s\nstderr:\n%s", err, cli.stdout.String(), cli.stderr.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not stop after signal context cancellation")
	}

	if !reflect.DeepEqual(recorder.snapshot(), []string{"engine-close", "notifier-shutdown"}) {
		t.Fatalf("shutdown order = %v, want [engine-close notifier-shutdown]", recorder.snapshot())
	}
	if gotOptions.Config.MachineName != "devbox" {
		t.Fatalf("engine config = %+v", gotOptions.Config)
	}
	if !gotOptions.FetchScreenSummary || !gotOptions.NotifyOnIdle {
		t.Fatalf("engine options = %+v, want summary and idle notifications enabled", gotOptions)
	}
	if gotOptions.Notifier == nil {
		t.Fatal("engine Notifier = nil")
	}
	if gotOptions.ScreenReader == nil {
		t.Fatal("engine ScreenReader = nil, want production hc reader")
	}
}

func TestRunMissingConfigShowsInitHint(t *testing.T) {
	cli := newTestCLI(t)
	missing := filepath.Join(t.TempDir(), "missing.toml")
	err := cli.app.Run([]string{"run", "--config", missing})
	if err == nil {
		t.Fatal("run error = nil, want missing config error")
	}
	if !strings.Contains(err.Error(), "herdr-notice init") {
		t.Fatalf("error = %q, want init hint", err)
	}
}
