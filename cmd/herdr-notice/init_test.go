package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/service"
)

func TestInitInteractiveFullURLSendsTestAndInstallsService(t *testing.T) {
	server, capture := newBarkServer(t)
	cli := newTestCLI(t)
	configPath := filepath.Join(t.TempDir(), "nested", "config.toml")
	const deviceKey = "device-key-123"
	fullURL := server.URL + "/bark/" + deviceKey + "/?ignored=1#fragment"

	cli.app.Stdin = strings.NewReader(fmt.Sprintf(
		"1\n%s\ndevbox\n1\n7\ny\ny\n",
		fullURL,
	))
	fake := &fakeServiceManager{
		status: service.ServiceStatus{
			Platform:       service.PlatformLinux,
			Installed:      true,
			Enabled:        true,
			Running:        true,
			State:          "running",
			DefinitionPath: "/tmp/herdr-notice.service",
			PID:            4321,
		},
	}
	var gotOptions service.Options
	cli.app.ServiceFactory = func(opts service.Options) (service.Manager, error) {
		gotOptions = opts
		return fake, nil
	}

	if err := cli.app.Run([]string{"init", "--config", configPath}); err != nil {
		t.Fatalf("init error = %v\nstdout:\n%s\nstderr:\n%s", err, cli.stdout.String(), cli.stderr.String())
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if cfg.MachineName != "devbox" || cfg.Scope != config.ScopeLocal || cfg.SubagentStuckTimeoutMinutes != 7 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.Notification.CooldownSeconds != 60 {
		t.Fatalf("init notification.cooldown_seconds = %d, want 60", cfg.Notification.CooldownSeconds)
	}
	if len(cfg.Bark.Endpoints) != 1 {
		t.Fatalf("endpoints = %d, want 1", len(cfg.Bark.Endpoints))
	}
	endpoint := cfg.Bark.Endpoints[0]
	if endpoint.Server != server.URL+"/bark" {
		t.Fatalf("endpoint.Server = %q, want %q", endpoint.Server, server.URL+"/bark")
	}
	if endpoint.DeviceKey != deviceKey || !endpoint.Enabled {
		t.Fatalf("unexpected endpoint: %+v", endpoint)
	}

	requests := capture.snapshot()
	if len(requests) != 1 {
		t.Fatalf("Bark requests = %d, want 1", len(requests))
	}
	if requests[0].Method != "POST" || requests[0].Path != "/bark/push" {
		t.Fatalf("request = %s %s, want POST /bark/push", requests[0].Method, requests[0].Path)
	}
	if got := requests[0].Payload["device_key"]; got != deviceKey {
		t.Fatalf("device_key = %#v, want %q", got, deviceKey)
	}
	title, _ := requests[0].Payload["title"].(string)
	if !strings.Contains(title, "devbox") || !strings.Contains(title, "测试通知") {
		t.Fatalf("title = %q, want device name and test label", title)
	}
	if level := requests[0].Payload["level"]; level != "active" {
		t.Fatalf("level = %#v, want active", level)
	}

	if calls := fake.callNames(); len(calls) != 2 || calls[0] != "install" || calls[1] != "status" {
		t.Fatalf("service calls = %v, want [install status]", calls)
	}
	if gotOptions.ConfigPath != configPath {
		t.Fatalf("service ConfigPath = %q, want %q", gotOptions.ConfigPath, configPath)
	}
	if gotOptions.BinaryPath != "/opt/herdr-notice/bin/herdr-notice" {
		t.Fatalf("service BinaryPath = %q", gotOptions.BinaryPath)
	}

	output := cli.stdout.String()
	for _, want := range []string{"配置已写入", "测试通知已发送", "守护进程已安装并启动", "running", "4321"} {
		if !strings.Contains(output, want) {
			t.Errorf("stdout missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, deviceKey) {
		t.Fatalf("stdout leaked Bark API key:\n%s", output)
	}
}

func TestInitInteractivePureKeySelfHostedAndEmptyRetry(t *testing.T) {
	server, capture := newBarkServer(t)
	cli := newTestCLI(t)
	configPath := filepath.Join(t.TempDir(), "config.toml")
	const deviceKey = "pure-key-456"

	cli.app.Stdin = strings.NewReader(fmt.Sprintf(
		"2\n%s\n\n%s\nmymac\n2\n0\ny\nn\n",
		server.URL,
		deviceKey,
	))
	fake := &fakeServiceManager{}
	cli.app.ServiceFactory = func(service.Options) (service.Manager, error) {
		return fake, nil
	}

	if err := cli.app.Run([]string{"init", "--config", configPath}); err != nil {
		t.Fatalf("init error = %v\nstdout:\n%s", err, cli.stdout.String())
	}
	if output := cli.stdout.String(); !strings.Contains(output, "Bark API Key 不能为空") {
		t.Fatalf("stdout did not report empty key retry:\n%s", output)
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if cfg.MachineName != "mymac" || cfg.Scope != config.ScopeAll || cfg.SubagentStuckTimeoutMinutes != 0 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.Bark.Endpoints[0].Server != server.URL || cfg.Bark.Endpoints[0].DeviceKey != deviceKey {
		t.Fatalf("unexpected endpoint: %+v", cfg.Bark.Endpoints[0])
	}

	requests := capture.snapshot()
	if len(requests) != 1 || requests[0].Path != "/push" {
		t.Fatalf("requests = %+v, want one POST /push", requests)
	}
	title, _ := requests[0].Payload["title"].(string)
	if !strings.Contains(title, "mymac") {
		t.Fatalf("title = %q, want machine name", title)
	}
	if group := requests[0].Payload["group"]; group != "herdr-notice/mymac" {
		t.Fatalf("group = %#v, want herdr-notice/mymac", group)
	}
	if calls := fake.callNames(); len(calls) != 0 {
		t.Fatalf("service calls = %v, want none", calls)
	}
	if output := cli.stdout.String(); !strings.Contains(output, "service install --config") {
		t.Fatalf("stdout missing manual service hint:\n%s", output)
	}
	if strings.Contains(cli.stdout.String(), deviceKey) {
		t.Fatalf("stdout leaked Bark API key:\n%s", cli.stdout.String())
	}
}

func TestInitNonInteractive(t *testing.T) {
	server, capture := newBarkServer(t)
	cli := newTestCLI(t)
	configPath := filepath.Join(t.TempDir(), "config.toml")
	fake := &fakeServiceManager{}
	cli.app.ServiceFactory = func(service.Options) (service.Manager, error) {
		return fake, nil
	}
	const deviceKey = "noninteractive-key"

	err := cli.app.Run([]string{
		"init",
		"--config", configPath,
		"--non-interactive",
		"--bark-key", deviceKey,
		"--bark-server", server.URL,
		"--machine-name", "edge-box",
		"--scope", "all",
		"--stuck-timeout", "0",
		"--send-test=false",
		"--install-service=false",
	})
	if err != nil {
		t.Fatalf("init error = %v\nstdout:\n%s", err, cli.stdout.String())
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	if cfg.MachineName != "edge-box" || cfg.Scope != config.ScopeAll || cfg.SubagentStuckTimeoutMinutes != 0 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.Bark.Endpoints[0].Server != server.URL || cfg.Bark.Endpoints[0].DeviceKey != deviceKey {
		t.Fatalf("unexpected endpoint: %+v", cfg.Bark.Endpoints[0])
	}
	if requests := capture.snapshot(); len(requests) != 0 {
		t.Fatalf("Bark requests = %d, want 0", len(requests))
	}
	if calls := fake.callNames(); len(calls) != 0 {
		t.Fatalf("service calls = %v, want none", calls)
	}
	if strings.Contains(cli.stdout.String(), deviceKey) {
		t.Fatalf("stdout leaked Bark API key:\n%s", cli.stdout.String())
	}
}

func TestInitNonInteractiveRequiresBarkKey(t *testing.T) {
	cli := newTestCLI(t)
	configPath := filepath.Join(t.TempDir(), "config.toml")
	err := cli.app.Run([]string{
		"init",
		"--config", configPath,
		"--non-interactive",
	})
	if err == nil {
		t.Fatal("init error = nil, want missing --bark-key error")
	}
	if !strings.Contains(err.Error(), "--bark-key") {
		t.Fatalf("error = %q, want --bark-key hint", err)
	}
}

func TestInitRejectsRedirectedInteractiveStdin(t *testing.T) {
	cli := newTestCLI(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	cli.app.Stdin = reader

	err = cli.app.Run([]string{
		"init",
		"--config", filepath.Join(t.TempDir(), "config.toml"),
	})
	if err == nil {
		t.Fatal("init error = nil, want non-terminal stdin error")
	}
	if !strings.Contains(err.Error(), "请在终端中运行") {
		t.Fatalf("error = %q, want terminal hint", err)
	}
}
