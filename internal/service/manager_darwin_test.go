//go:build darwin

package service

import (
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

func darwinTestManager(t *testing.T, runner *fakeCommandRunner) (*darwinManager, string) {
	t.Helper()
	home := t.TempDir()
	manager, err := newDarwinManager(Options{
		HomeDir:    home,
		BinaryPath: filepath.Join(home, "bin", "herdr-notice"),
		ConfigPath: filepath.Join(home, ".config", "herdr-notice", "config.toml"),
		WorkDir:    home,
		LogDir:     filepath.Join(home, "Library", "Logs", "herdr-notice"),
		Output:     io.Discard,
	}, runner)
	if err != nil {
		t.Fatalf("newDarwinManager() error = %v", err)
	}
	return manager, home
}

func TestDarwinInstall(t *testing.T) {
	runner := &fakeCommandRunner{}
	manager, home := darwinTestManager(t, runner)
	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "launchctl" && slices.Equal(args, []string{"print", manager.target()}):
			return nil, errors.New("service not loaded")
		case name == "launchctl" && slices.Equal(args, []string{"bootstrap", manager.domain(), manager.plistPath}):
			return nil, nil
		case name == "launchctl" && slices.Equal(args, []string{"kickstart", manager.target()}):
			return nil, nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}

	if err := manager.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", LaunchdLabel+".plist")
	data, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("ReadFile(plist) error = %v", err)
	}
	plist := string(data)
	for _, want := range []string{
		"<key>KeepAlive</key>",
		"<key>RunAtLoad</key>",
		"/opt/homebrew/bin:/usr/local/bin:" + filepath.Join(home, ".local", "bin") + ":/usr/bin:/bin:/usr/sbin:/sbin",
		filepath.Join(home, "Library", "Logs", "herdr-notice", "stdout.log"),
		filepath.Join(home, "Library", "Logs", "herdr-notice", "stderr.log"),
		filepath.Join(home, "bin", "herdr-notice"),
		filepath.Join(home, ".config", "herdr-notice", "config.toml"),
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist missing %q:\n%s", want, plist)
		}
	}
	if info, err := os.Stat(manager.opts.LogDir); err != nil || !info.IsDir() {
		t.Fatalf("launchd log directory missing: %v", err)
	}
	assertCommandCall(t, runner, 0, "launchctl", "print", manager.target())
	assertCommandCall(t, runner, 1, "launchctl", "bootstrap", manager.domain(), manager.plistPath)
	assertCommandCall(t, runner, 2, "launchctl", "kickstart", manager.target())
}

func TestDarwinInstallReloadsLoadedAgent(t *testing.T) {
	runner := &fakeCommandRunner{}
	manager, _ := darwinTestManager(t, runner)
	runner.respond = func(name string, args []string) ([]byte, error) {
		if name != "launchctl" {
			return nil, unexpectedCommand(name, args)
		}
		return nil, nil
	}

	if err := manager.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "launchctl", "print", manager.target())
	assertCommandCall(t, runner, 1, "launchctl", "bootout", manager.target())
	assertCommandCall(t, runner, 2, "launchctl", "bootstrap", manager.domain(), manager.plistPath)
	assertCommandCall(t, runner, 3, "launchctl", "kickstart", manager.target())
}

func TestDarwinLifecycleCommands(t *testing.T) {
	ctx := context.Background()
	runner := &fakeCommandRunner{}
	manager, _ := darwinTestManager(t, runner)
	plistPath := filepath.Join(manager.opts.HomeDir, "Library", "LaunchAgents", LaunchdLabel+".plist")
	if err := writeFileAtomic(plistPath, []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "launchctl" && slices.Equal(args, []string{"print", manager.target()}):
			return nil, errors.New("not loaded")
		case name == "launchctl" && slices.Equal(args, []string{"bootstrap", manager.domain(), manager.plistPath}):
			return nil, nil
		case name == "launchctl" && slices.Equal(args, []string{"kickstart", manager.target()}):
			return nil, nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	if err := manager.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "launchctl", "print", manager.target())
	assertCommandCall(t, runner, 1, "launchctl", "bootstrap", manager.domain(), manager.plistPath)
	assertCommandCall(t, runner, 2, "launchctl", "kickstart", manager.target())

	runner.calls = nil
	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "launchctl" && slices.Equal(args, []string{"print", manager.target()}):
			return []byte("state = running\npid = 99\n"), nil
		case name == "launchctl" && slices.Equal(args, []string{"bootout", manager.target()}):
			return nil, nil
		case name == "launchctl" && slices.Equal(args, []string{"kickstart", "-k", manager.target()}):
			return nil, nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	if err := manager.Stop(ctx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "launchctl", "print", manager.target())
	assertCommandCall(t, runner, 1, "launchctl", "bootout", manager.target())

	runner.calls = nil
	if err := manager.Restart(ctx); err != nil {
		t.Fatalf("Restart() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "launchctl", "print", manager.target())
	assertCommandCall(t, runner, 1, "launchctl", "kickstart", "-k", manager.target())

	runner.calls = nil
	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "launchctl" && slices.Equal(args, []string{"print", manager.target()}):
			return []byte("state = running\npid = 99\n"), nil
		case name == "launchctl" && slices.Equal(args, []string{"bootout", manager.target()}):
			return nil, nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	if err := manager.Uninstall(ctx); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "launchctl", "print", manager.target())
	assertCommandCall(t, runner, 1, "launchctl", "bootout", manager.target())
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatalf("plist still exists after Uninstall: %v", err)
	}
}

func TestDarwinStartRejectsMissingPlist(t *testing.T) {
	manager, _ := darwinTestManager(t, &fakeCommandRunner{})
	if err := manager.Start(context.Background()); err == nil {
		t.Fatal("Start() without plist error = nil")
	}
}

func TestDarwinStatus(t *testing.T) {
	ctx := context.Background()
	runner := &fakeCommandRunner{}
	manager, _ := darwinTestManager(t, runner)

	status, err := manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() missing plist error = %v", err)
	}
	if status.Installed || status.State != "not-installed" || status.DefinitionPath != manager.plistPath {
		t.Fatalf("Status() missing plist = %#v", status)
	}

	if err := writeFileAtomic(manager.plistPath, []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner.respond = func(name string, args []string) ([]byte, error) {
		if name == "launchctl" && slices.Equal(args, []string{"print", manager.target()}) {
			return []byte("state = running\npid = 2468\n"), nil
		}
		return nil, unexpectedCommand(name, args)
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !status.Installed || !status.Enabled || !status.Running || status.PID != 2468 || status.State != "running" {
		t.Fatalf("Status() = %#v", status)
	}

	runner.respond = func(name string, args []string) ([]byte, error) {
		return nil, fmt.Errorf("%s failed", name)
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() not-loaded error = %v", err)
	}
	if !status.Installed || status.Running || status.State != "not-loaded" {
		t.Fatalf("Status() not-loaded = %#v", status)
	}
}

func TestDarwinPlatform(t *testing.T) {
	manager, _ := darwinTestManager(t, &fakeCommandRunner{})
	if manager.Platform() != PlatformDarwin {
		t.Fatalf("Platform() = %q, want %q", manager.Platform(), PlatformDarwin)
	}
}
