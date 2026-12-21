//go:build linux

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func linuxTestManager(t *testing.T, runner *fakeCommandRunner) (*linuxManager, *bytes.Buffer, string) {
	t.Helper()
	home := t.TempDir()
	output := &bytes.Buffer{}
	manager, err := newLinuxManager(Options{
		HomeDir:    home,
		BinaryPath: filepath.Join(home, "bin", "herdr-notice"),
		ConfigPath: filepath.Join(home, ".config", "herdr-notice", "config.toml"),
		WorkDir:    home,
		LogDir:     filepath.Join(home, ".local", "state", "herdr-notice"),
		UserName:   "alice",
		Output:     output,
	}, runner)
	if err != nil {
		t.Fatalf("newLinuxManager() error = %v", err)
	}
	return manager, output, home
}

func TestLinuxInstall(t *testing.T) {
	runner := &fakeCommandRunner{
		respond: func(name string, args []string) ([]byte, error) {
			switch {
			case name == "systemctl" && slices.Equal(args, []string{"--user", "daemon-reload"}):
				return nil, nil
			case name == "systemctl" && slices.Equal(args, []string{"--user", "enable", "--now", SystemdUnitName}):
				return nil, nil
			case name == "loginctl" && slices.Equal(args, []string{"show-user", "alice", "--property=Linger"}):
				return []byte("Linger=no\n"), nil
			default:
				return nil, unexpectedCommand(name, args)
			}
		},
	}
	manager, output, home := linuxTestManager(t, runner)
	if err := manager.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	unitPath := filepath.Join(home, ".config", "systemd", "user", SystemdUnitName)
	data, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("ReadFile(unit) error = %v", err)
	}
	unit := string(data)
	binaryPath := filepath.Join(home, "bin", "herdr-notice")
	configPath := filepath.Join(home, ".config", "herdr-notice", "config.toml")
	if !strings.Contains(unit, "ExecStart="+binaryPath+" run --config "+configPath) {
		t.Fatalf("unit has unexpected ExecStart:\n%s", unit)
	}
	if !strings.Contains(unit, "Restart=on-failure") || !strings.Contains(unit, "WantedBy=default.target") {
		t.Fatalf("unit missing restart/install settings:\n%s", unit)
	}
	info, err := os.Stat(unitPath)
	if err != nil {
		t.Fatalf("Stat(unit) error = %v", err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("unit mode = %o, want 644", info.Mode().Perm())
	}

	assertCommandCall(t, runner, 0, "systemctl", "--user", "daemon-reload")
	assertCommandCall(t, runner, 1, "systemctl", "--user", "enable", "--now", SystemdUnitName)
	assertCommandCall(t, runner, 2, "loginctl", "show-user", "alice", "--property=Linger")
	if !strings.Contains(output.String(), "loginctl enable-linger alice") {
		t.Fatalf("Install() output missing linger hint: %q", output.String())
	}
}

func TestLinuxInstallLingerEnabled(t *testing.T) {
	runner := &fakeCommandRunner{
		respond: func(name string, args []string) ([]byte, error) {
			switch name {
			case "systemctl":
				return nil, nil
			case "loginctl":
				return []byte("Linger=yes\n"), nil
			default:
				return nil, unexpectedCommand(name, args)
			}
		},
	}
	manager, output, _ := linuxTestManager(t, runner)
	if err := manager.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("Install() output = %q, want empty", output.String())
	}
}

func TestLinuxInstallLingerCheckFailure(t *testing.T) {
	runner := &fakeCommandRunner{
		respond: func(name string, args []string) ([]byte, error) {
			switch name {
			case "systemctl":
				return nil, nil
			case "loginctl":
				return nil, errors.New("loginctl unavailable")
			default:
				return nil, unexpectedCommand(name, args)
			}
		},
	}
	manager, output, _ := linuxTestManager(t, runner)
	if err := manager.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if !strings.Contains(output.String(), "loginctl enable-linger alice") {
		t.Fatalf("Install() output missing fallback linger hint: %q", output.String())
	}
}

func TestLinuxInstallCommandFailure(t *testing.T) {
	runner := &fakeCommandRunner{
		respond: func(name string, args []string) ([]byte, error) {
			switch {
			case name == "systemctl" && slices.Equal(args, []string{"--user", "daemon-reload"}):
				return nil, nil
			case name == "systemctl" && slices.Equal(args, []string{"--user", "enable", "--now", SystemdUnitName}):
				return []byte("Failed to connect to bus"), errors.New("exit status 1")
			default:
				return nil, unexpectedCommand(name, args)
			}
		},
	}
	manager, _, home := linuxTestManager(t, runner)
	err := manager.Install(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("Install() error = %v, want command output", err)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".config", "systemd", "user", SystemdUnitName)); statErr != nil {
		t.Fatalf("unit was not written before command failure: %v", statErr)
	}
}

func TestLinuxLifecycleCommands(t *testing.T) {
	runner := &fakeCommandRunner{
		respond: func(name string, args []string) ([]byte, error) {
			if name == "systemctl" || name == "loginctl" {
				return nil, nil
			}
			return nil, unexpectedCommand(name, args)
		},
	}
	manager, _, home := linuxTestManager(t, runner)
	ctx := context.Background()

	if err := manager.Start(ctx); err == nil {
		t.Fatal("Start() before Install error = nil")
	}
	if err := manager.Stop(ctx); err != nil {
		t.Fatalf("Stop() before Install error = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("Stop() before Install ran commands: %#v", runner.calls)
	}

	if err := manager.Install(ctx); err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	runner.calls = nil

	if err := manager.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "systemctl", "--user", "start", SystemdUnitName)

	if err := manager.Stop(ctx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	assertCommandCall(t, runner, 1, "systemctl", "--user", "stop", SystemdUnitName)

	if err := manager.Restart(ctx); err != nil {
		t.Fatalf("Restart() error = %v", err)
	}
	assertCommandCall(t, runner, 2, "systemctl", "--user", "restart", SystemdUnitName)

	if err := manager.Uninstall(ctx); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	assertCommandCall(t, runner, 3, "systemctl", "--user", "disable", "--now", SystemdUnitName)
	assertCommandCall(t, runner, 4, "systemctl", "--user", "daemon-reload")
	unitPath := filepath.Join(home, ".config", "systemd", "user", SystemdUnitName)
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Fatalf("unit still exists after Uninstall: %v", err)
	}

	runner.calls = nil
	if err := manager.Uninstall(ctx); err != nil {
		t.Fatalf("second Uninstall() error = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("idempotent Uninstall() ran commands: %#v", runner.calls)
	}
}

func TestLinuxStatus(t *testing.T) {
	ctx := context.Background()
	runner := &fakeCommandRunner{}
	manager, _, home := linuxTestManager(t, runner)
	unitPath := filepath.Join(home, ".config", "systemd", "user", SystemdUnitName)

	status, err := manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() missing unit error = %v", err)
	}
	if status.Installed || status.Running || status.State != "not-installed" || status.DefinitionPath != unitPath {
		t.Fatalf("Status() missing unit = %#v", status)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("Status() without unit ran commands: %#v", runner.calls)
	}

	if err := writeFileAtomic(unitPath, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "systemctl" && slices.Equal(args, []string{
			"--user", "show", SystemdUnitName, "--property=ActiveState,UnitFileState,MainPID", "--no-pager",
		}):
			return []byte("ActiveState=active\nUnitFileState=enabled\nMainPID=4321\n"), nil
		case name == "loginctl":
			return []byte("Linger=yes\n"), nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !status.Installed || !status.Enabled || !status.Running || status.PID != 4321 || status.State != "running" {
		t.Fatalf("Status() = %#v", status)
	}
	if len(status.Hints) != 0 {
		t.Fatalf("Status() hints = %#v, want none", status.Hints)
	}

	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "systemctl":
			return []byte("ActiveState=inactive\nUnitFileState=enabled\nMainPID=0\n"), nil
		case name == "loginctl":
			return []byte("Linger=no\n"), nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() inactive error = %v", err)
	}
	if !status.Installed || !status.Enabled || status.Running || status.State != "stopped" {
		t.Fatalf("Status() inactive = %#v", status)
	}
	if len(status.Hints) != 1 || !strings.Contains(status.Hints[0], "loginctl enable-linger alice") {
		t.Fatalf("Status() inactive hints = %#v", status.Hints)
	}

	runner.respond = func(name string, args []string) ([]byte, error) {
		if name == "systemctl" {
			return []byte("Failed to connect to bus"), errors.New("exit status 1")
		}
		return nil, unexpectedCommand(name, args)
	}
	status, err = manager.Status(ctx)
	if err == nil {
		t.Fatal("Status() command failure error = nil")
	}
	if status.State != "unknown" || !status.Installed {
		t.Fatalf("Status() command failure = %#v", status)
	}
}

func TestLinuxPlatform(t *testing.T) {
	manager, _, _ := linuxTestManager(t, &fakeCommandRunner{})
	if manager.Platform() != PlatformLinux {
		t.Fatalf("Platform() = %q, want %q", manager.Platform(), PlatformLinux)
	}
}

func TestNewManagerLinuxDefaults(t *testing.T) {
	home := t.TempDir()
	manager, err := NewManager(Options{
		HomeDir: home,
		Output:  io.Discard,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	linux, ok := manager.(*linuxManager)
	if !ok {
		t.Fatalf("NewManager() type = %T, want *linuxManager", manager)
	}
	if linux.opts.ConfigPath != filepath.Join(home, ".config", "herdr-notice", "config.toml") {
		t.Fatalf("ConfigPath = %q", linux.opts.ConfigPath)
	}
	if linux.opts.WorkDir != home {
		t.Fatalf("WorkDir = %q, want %q", linux.opts.WorkDir, home)
	}
	if linux.unitPath != filepath.Join(home, ".config", "systemd", "user", SystemdUnitName) {
		t.Fatalf("unitPath = %q", linux.unitPath)
	}
}

func TestParseLingerOutput(t *testing.T) {
	tests := []struct {
		input   string
		enabled bool
		ok      bool
	}{
		{input: "Linger=yes\n", enabled: true, ok: true},
		{input: "yes\n", enabled: true, ok: true},
		{input: "Linger=no\n", enabled: false, ok: true},
		{input: "no\n", enabled: false, ok: true},
		{input: "unexpected\n", enabled: false, ok: false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.input), func(t *testing.T) {
			enabled, ok := parseLingerOutput(tt.input)
			if enabled != tt.enabled || ok != tt.ok {
				t.Fatalf("parseLingerOutput(%q) = %v, %v; want %v, %v", tt.input, enabled, ok, tt.enabled, tt.ok)
			}
		})
	}
}
