package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/engine"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/service"
)

func statusTestSnapshot() *hc.Snapshot {
	return &hc.Snapshot{
		Terminals: []hc.Terminal{
			{
				Address: "t1",
				State:   "live",
				Title:   "main task",
				Status:  &hc.Status{State: "working"},
			},
			{
				Address: "t2",
				State:   "live",
				Parent:  ptr("t1"),
				Title:   "sub task",
				Labels:  map[string]string{engine.LabelNotice: string(engine.PolicyStuckOnly)},
			},
			{
				Address: "t3",
				State:   "live",
				Title:   "plain shell",
			},
			{
				Address: "box/t4",
				State:   "live",
				Title:   "remote task",
				Status:  &hc.Status{State: "working"},
			},
		},
	}
}

func TestStatusJSONIncludesRolesPoliciesAndMaskedEndpoint(t *testing.T) {
	cfgPath := saveTestConfig(t, testConfig("https://api.day.app", "status-secret-key"))
	cli := newTestCLI(t)
	fake := &fakeServiceManager{
		status: service.ServiceStatus{
			Platform:       service.PlatformLinux,
			Installed:      true,
			Enabled:        true,
			Running:        true,
			State:          "running",
			DefinitionPath: "/home/test/.config/systemd/user/herdr-notice.service",
			PID:            987,
		},
	}
	var gotOptions service.Options
	cli.app.ServiceFactory = func(opts service.Options) (service.Manager, error) {
		gotOptions = opts
		return fake, nil
	}
	cli.app.SnapshotLoader = func(context.Context, config.Config, *slog.Logger) (*hc.Snapshot, error) {
		return statusTestSnapshot(), nil
	}

	if err := cli.app.Run([]string{"status", "--config", cfgPath, "--json"}); err != nil {
		t.Fatalf("status error = %v\nstdout:\n%s\nstderr:\n%s", err, cli.stdout.String(), cli.stderr.String())
	}
	if strings.Contains(cli.stdout.String(), "status-secret-key") {
		t.Fatalf("status JSON leaked Bark API key:\n%s", cli.stdout.String())
	}

	var report statusReport
	if err := json.Unmarshal(cli.stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode status JSON: %v\n%s", err, cli.stdout.String())
	}
	if report.ConfigPath != cfgPath || report.DeviceName != "devbox" || report.Scope != config.ScopeLocal {
		t.Fatalf("unexpected report header: %+v", report)
	}
	if len(report.BarkEndpoints) != 1 {
		t.Fatalf("endpoints = %d, want 1", len(report.BarkEndpoints))
	}
	if report.BarkEndpoints[0].KeyMask != maskSecret("status-secret-key") {
		t.Fatalf("key mask = %q", report.BarkEndpoints[0].KeyMask)
	}
	if !report.Service.Running || report.Service.PID != 987 || report.ServiceError != "" {
		t.Fatalf("unexpected service report: %+v, err=%q", report.Service, report.ServiceError)
	}
	if !report.HC.Available || len(report.HC.Terminals) != 3 {
		t.Fatalf("hc report = %+v, want 3 local terminals", report.HC)
	}
	roles := make(map[string]engine.TerminalSnapshot, len(report.HC.Terminals))
	for _, terminal := range report.HC.Terminals {
		roles[terminal.Address] = terminal
	}
	if roles["t1"].Role != engine.RoleMain || roles["t1"].Policy != engine.PolicyDefault {
		t.Fatalf("t1 = %+v", roles["t1"])
	}
	if roles["t2"].Role != engine.RoleSubagent || roles["t2"].Policy != engine.PolicyStuckOnly {
		t.Fatalf("t2 = %+v", roles["t2"])
	}
	if roles["t3"].Role != engine.RoleShell || roles["t3"].Policy != engine.PolicyDefault {
		t.Fatalf("t3 = %+v", roles["t3"])
	}
	if _, ok := roles["box/t4"]; ok {
		t.Fatal("remote terminal box/t4 was not filtered by scope=local")
	}
	if gotOptions.ConfigPath != cfgPath || gotOptions.BinaryPath != "/opt/herdr-notice/bin/herdr-notice" {
		t.Fatalf("service options = %+v", gotOptions)
	}
}

func TestStatusHumanOutputAndHCUnavailable(t *testing.T) {
	cfgPath := saveTestConfig(t, testConfig("https://api.day.app", "human-status-secret"))
	cli := newTestCLI(t)
	cli.app.ServiceFactory = func(service.Options) (service.Manager, error) {
		return &fakeServiceManager{
			status: service.ServiceStatus{
				Platform:  service.PlatformDarwin,
				Installed: true,
				Running:   true,
				State:     "running",
			},
		}, nil
	}
	cli.app.SnapshotLoader = func(context.Context, config.Config, *slog.Logger) (*hc.Snapshot, error) {
		return statusTestSnapshot(), nil
	}

	if err := cli.app.Run([]string{"status", "--config", cfgPath}); err != nil {
		t.Fatalf("status error = %v\nstdout:\n%s", err, cli.stdout.String())
	}
	output := cli.stdout.String()
	for _, want := range []string{
		"配置路径: " + cfgPath,
		"设备名: devbox",
		"多机范围: local",
		"t1 | role=main | policy=default",
		"t2 | role=subagent | policy=stuck-only",
		"t3 | role=shell | policy=default",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("stdout missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "box/t4") {
		t.Fatalf("stdout contains remote terminal filtered by local scope:\n%s", output)
	}
	if strings.Contains(output, "human-status-secret") {
		t.Fatalf("stdout leaked Bark API key:\n%s", output)
	}

	t.Run("hc unavailable", func(t *testing.T) {
		cli := newTestCLI(t)
		cli.app.ServiceFactory = func(service.Options) (service.Manager, error) {
			return &fakeServiceManager{status: service.ServiceStatus{State: "stopped"}}, nil
		}
		cli.app.SnapshotLoader = func(context.Context, config.Config, *slog.Logger) (*hc.Snapshot, error) {
			return nil, errors.New("hc executable not found")
		}
		if err := cli.app.Run([]string{"status", "--config", cfgPath}); err != nil {
			t.Fatalf("status with unavailable hc error = %v", err)
		}
		output := cli.stdout.String()
		if !strings.Contains(output, "hc: 不可达") || !strings.Contains(output, "hc executable not found") {
			t.Fatalf("stdout missing unavailable hc status:\n%s", output)
		}
	})
}

func TestStatusJSONHCUnavailable(t *testing.T) {
	cfgPath := saveTestConfig(t, testConfig("https://api.day.app", "json-status-secret"))
	cli := newTestCLI(t)
	cli.app.ServiceFactory = func(service.Options) (service.Manager, error) {
		return &fakeServiceManager{}, nil
	}
	cli.app.SnapshotLoader = func(context.Context, config.Config, *slog.Logger) (*hc.Snapshot, error) {
		return nil, errors.New("hc is offline")
	}
	if err := cli.app.Run([]string{"status", "--config", cfgPath, "--json"}); err != nil {
		t.Fatalf("status JSON error = %v", err)
	}
	var report statusReport
	if err := json.Unmarshal(cli.stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode status JSON: %v", err)
	}
	if report.HC.Available {
		t.Fatal("HC.Available = true, want false")
	}
	if !strings.Contains(report.HC.Error, "hc is offline") {
		t.Fatalf("HC.Error = %q", report.HC.Error)
	}
	if len(report.HC.Terminals) != 0 {
		t.Fatalf("HC.Terminals = %v, want empty", report.HC.Terminals)
	}
}

func TestStatusMissingConfigShowsInitHint(t *testing.T) {
	cli := newTestCLI(t)
	missing := filepath.Join(t.TempDir(), "missing.toml")
	err := cli.app.Run([]string{"status", "--config", missing})
	if err == nil || !strings.Contains(err.Error(), "herdr-notice init") {
		t.Fatalf("status error = %v, want init hint", err)
	}
}
