//go:build windows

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

func windowsTestManager(t *testing.T, runner *fakeCommandRunner) (*windowsManager, Options) {
	t.Helper()
	root := t.TempDir()
	opts := Options{
		HomeDir:             root,
		BinaryPath:          filepath.Join(root, "AppData", "Local", "herdr-notice", "herdr-notice.exe"),
		ConfigPath:          filepath.Join(root, "AppData", "Roaming", "herdr-notice", "config.toml"),
		WorkDir:             root,
		LogDir:              filepath.Join(root, "AppData", "Local", "herdr-notice", "logs"),
		UserName:            `TESTPC\Alice`,
		WindowsLauncherPath: filepath.Join(root, "AppData", "Local", "herdr-notice", "run-hidden.vbs"),
		Output:              io.Discard,
	}
	manager, err := newWindowsManager(opts, runner)
	if err != nil {
		t.Fatalf("newWindowsManager() error = %v", err)
	}
	return manager, manager.opts
}

func TestWindowsInstall(t *testing.T) {
	runner := &fakeCommandRunner{}
	manager, opts := windowsTestManager(t, runner)
	var capturedXML string
	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "schtasks" && slices.Equal(args, []string{"/Query", "/TN", WindowsTaskName}):
			return nil, errors.New("task not found")
		case name == "schtasks" && len(args) == 6 && slices.Equal(args[:4], []string{"/Create", "/TN", WindowsTaskName, "/XML"}) && args[5] == "/F":
			data, err := os.ReadFile(args[4])
			if err != nil {
				return nil, err
			}
			capturedXML = string(data)
			return nil, nil
		case name == "schtasks" && slices.Equal(args, []string{"/Run", "/TN", WindowsTaskName}):
			return nil, nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}

	if err := manager.Install(context.Background()); err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	launcher, err := os.ReadFile(opts.WindowsLauncherPath)
	if err != nil {
		t.Fatalf("ReadFile(launcher) error = %v", err)
	}
	script := decodeUTF16LEWithBOM(t, launcher)
	for _, want := range []string{
		opts.BinaryPath,
		opts.ConfigPath,
		"run --config",
		", 0, True)",
		"WScript.Quit exitCode",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("VBS launcher missing %q:\n%s", want, script)
		}
	}
	for _, want := range []string{
		"<LogonTrigger>",
		"<LogonType>InteractiveToken</LogonType>",
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<RestartOnFailure>",
		"<Command>wscript.exe</Command>",
	} {
		if !strings.Contains(capturedXML, want) {
			t.Errorf("captured task XML missing %q:\n%s", want, capturedXML)
		}
	}
	if info, err := os.Stat(opts.LogDir); err != nil || !info.IsDir() {
		t.Fatalf("log directory missing: %v", err)
	}
	assertCommandCall(t, runner, 0, "schtasks", "/Query", "/TN", WindowsTaskName)
	if runner.calls[1].name != "schtasks" || runner.calls[1].args[0] != "/Create" {
		t.Fatalf("second call = %#v, want schtasks /Create", runner.calls[1])
	}
	assertCommandCall(t, runner, 2, "schtasks", "/Run", "/TN", WindowsTaskName)
}

func TestWindowsLifecycleCommands(t *testing.T) {
	ctx := context.Background()
	runner := &fakeCommandRunner{}
	manager, opts := windowsTestManager(t, runner)

	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "schtasks" && slices.Equal(args, []string{"/Query", "/TN", WindowsTaskName}):
			return nil, nil
		case name == "schtasks" && slices.Equal(args, []string{"/Run", "/TN", WindowsTaskName}):
			return nil, nil
		case name == "schtasks" && slices.Equal(args, []string{"/End", "/TN", WindowsTaskName}):
			return nil, nil
		case name == "powershell.exe":
			return []byte("1234\n"), nil
		case name == "taskkill":
			return nil, nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}

	if err := manager.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "schtasks", "/Query", "/TN", WindowsTaskName)
	assertCommandCall(t, runner, 1, "schtasks", "/Run", "/TN", WindowsTaskName)

	runner.calls = nil
	if err := manager.Stop(ctx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "schtasks", "/Query", "/TN", WindowsTaskName)
	assertCommandCall(t, runner, 1, "schtasks", "/End", "/TN", WindowsTaskName)
	if runner.calls[2].name != "powershell.exe" {
		t.Fatalf("Stop() third call = %#v, want powershell.exe", runner.calls[2])
	}
	assertCommandCall(t, runner, 3, "taskkill", "/PID", "1234", "/T", "/F")

	runner.calls = nil
	if err := manager.Restart(ctx); err != nil {
		t.Fatalf("Restart() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "schtasks", "/Query", "/TN", WindowsTaskName)
	assertCommandCall(t, runner, 1, "schtasks", "/End", "/TN", WindowsTaskName)
	if runner.calls[2].name != "powershell.exe" {
		t.Fatalf("Restart() third call = %#v, want powershell.exe", runner.calls[2])
	}
	assertCommandCall(t, runner, 3, "taskkill", "/PID", "1234", "/T", "/F")
	assertCommandCall(t, runner, 4, "schtasks", "/Query", "/TN", WindowsTaskName)
	assertCommandCall(t, runner, 5, "schtasks", "/Run", "/TN", WindowsTaskName)

	if err := writeFileAtomic(opts.WindowsLauncherPath, []byte("vbs"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner.calls = nil
	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "schtasks" && slices.Equal(args, []string{"/Query", "/TN", WindowsTaskName}):
			return nil, nil
		case name == "schtasks" && slices.Equal(args, []string{"/End", "/TN", WindowsTaskName}):
			return nil, nil
		case name == "schtasks" && slices.Equal(args, []string{"/Delete", "/TN", WindowsTaskName, "/F"}):
			return nil, nil
		case name == "powershell.exe":
			return []byte("1234\n"), nil
		case name == "taskkill":
			return nil, nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	if err := manager.Uninstall(ctx); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	assertCommandCall(t, runner, 0, "schtasks", "/Query", "/TN", WindowsTaskName)
	assertCommandCall(t, runner, 1, "schtasks", "/End", "/TN", WindowsTaskName)
	assertCommandCall(t, runner, 2, "schtasks", "/Delete", "/TN", WindowsTaskName, "/F")
	if _, err := os.Stat(opts.WindowsLauncherPath); !os.IsNotExist(err) {
		t.Fatalf("launcher still exists after Uninstall: %v", err)
	}
}

func TestWindowsStatus(t *testing.T) {
	ctx := context.Background()
	runner := &fakeCommandRunner{}
	manager, _ := windowsTestManager(t, runner)

	runner.respond = func(name string, args []string) ([]byte, error) {
		if name == "schtasks" {
			return nil, errors.New("task not found")
		}
		return nil, unexpectedCommand(name, args)
	}
	status, err := manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() missing task error = %v", err)
	}
	if status.Installed || status.Running || status.State != "not-installed" {
		t.Fatalf("Status() missing task = %#v", status)
	}

	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "schtasks" && slices.Equal(args, []string{"/Query", "/TN", WindowsTaskName}):
			return nil, nil
		case name == "powershell.exe":
			return []byte("2468\n"), nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !status.Installed || !status.Enabled || !status.Running || status.PID != 2468 || status.State != "running" {
		t.Fatalf("Status() = %#v", status)
	}

	runner.respond = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "schtasks":
			return nil, nil
		case name == "powershell.exe":
			return nil, errors.New("powershell unavailable")
		case name == "tasklist":
			return []byte("\"herdr-notice.exe\",\"4321\",\"Console\",\"1\",\"12,345 K\"\n"), nil
		default:
			return nil, unexpectedCommand(name, args)
		}
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatalf("Status() tasklist fallback error = %v", err)
	}
	if !status.Running || status.PID != 4321 {
		t.Fatalf("Status() tasklist fallback = %#v", status)
	}
}

func TestWindowsPlatform(t *testing.T) {
	manager, _ := windowsTestManager(t, &fakeCommandRunner{})
	if manager.Platform() != PlatformWindows {
		t.Fatalf("Platform() = %q, want %q", manager.Platform(), PlatformWindows)
	}
}

func TestWindowsFindDaemonPIDsFiltersCurrentProcess(t *testing.T) {
	runner := &fakeCommandRunner{
		respond: func(name string, args []string) ([]byte, error) {
			if name == "powershell.exe" {
				return []byte(fmt.Sprintf("%d\n1234\n", os.Getpid())), nil
			}
			return nil, unexpectedCommand(name, args)
		},
	}
	manager, _ := windowsTestManager(t, runner)
	pids, err := manager.findDaemonPIDs(context.Background())
	if err != nil {
		t.Fatalf("findDaemonPIDs() error = %v", err)
	}
	if slices.Contains(pids, os.Getpid()) {
		t.Fatalf("findDaemonPIDs() included current PID %d: %v", os.Getpid(), pids)
	}
	if len(pids) != 1 || pids[0] != 1234 {
		t.Fatalf("findDaemonPIDs() = %v, want [1234]", pids)
	}
}
