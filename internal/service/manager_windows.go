//go:build windows

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type windowsManager struct {
	opts     Options
	runner   commandRunner
	taskName string
}

func newPlatformManager(opts Options) (Manager, error) {
	return newWindowsManager(opts, execCommandRunner{})
}

func newWindowsManager(opts Options, runner commandRunner) (*windowsManager, error) {
	prepared, err := prepareWindowsOptions(opts)
	if err != nil {
		return nil, err
	}
	if runner == nil {
		runner = execCommandRunner{}
	}
	return &windowsManager{
		opts:     prepared,
		runner:   runner,
		taskName: WindowsTaskName,
	}, nil
}

func prepareWindowsOptions(opts Options) (Options, error) {
	home, err := resolveHome(opts.HomeDir)
	if err != nil {
		return Options{}, err
	}
	opts.HomeDir = home

	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if localAppData == "" {
		localAppData = filepath.Join(home, "AppData", "Local")
	}
	localAppData, err = absolutePath("LOCALAPPDATA", localAppData)
	if err != nil {
		return Options{}, err
	}

	if strings.TrimSpace(opts.ConfigPath) == "" {
		appData := strings.TrimSpace(os.Getenv("APPDATA"))
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		opts.ConfigPath = filepath.Join(appData, "herdr-notice", "config.toml")
	}
	if strings.TrimSpace(opts.LogDir) == "" {
		opts.LogDir = filepath.Join(localAppData, "herdr-notice", "logs")
	}
	if strings.TrimSpace(opts.WindowsLauncherPath) == "" {
		opts.WindowsLauncherPath = filepath.Join(localAppData, "herdr-notice", "run-hidden.vbs")
	}
	if strings.TrimSpace(opts.UserName) == "" {
		opts.UserName = currentUserName()
	}
	return finalizeOptions(opts)
}

func (m *windowsManager) Platform() Platform {
	return PlatformWindows
}

func (m *windowsManager) Install(ctx context.Context) error {
	taskXML, err := RenderWindowsTaskXML(m.opts)
	if err != nil {
		return err
	}
	launcher, err := renderWindowsLauncherVBS(m.opts)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.opts.LogDir, 0o700); err != nil {
		return fmt.Errorf("service: create Windows log directory %q: %w", m.opts.LogDir, err)
	}
	if err := writeFileAtomic(m.opts.WindowsLauncherPath, launcher, 0o600); err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "herdr-notice-task-*.xml")
	if err != nil {
		return fmt.Errorf("service: create temporary task XML: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(taskXML); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("service: write temporary task XML: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("service: close temporary task XML: %w", err)
	}

	installed, err := m.taskExists(ctx)
	if err != nil {
		return err
	}
	if installed {
		_, _ = m.runner.Run(ctx, "schtasks", "/End", "/TN", m.taskName)
		if err := m.stopDaemonProcesses(ctx); err != nil {
			return err
		}
	}
	if _, err := runCommand(ctx, m.runner, "schtasks", "/Create", "/TN", m.taskName, "/XML", tmpName, "/F"); err != nil {
		return err
	}
	if _, err := runCommand(ctx, m.runner, "schtasks", "/Run", "/TN", m.taskName); err != nil {
		return err
	}
	return nil
}

func (m *windowsManager) Uninstall(ctx context.Context) error {
	installed, err := m.taskExists(ctx)
	if err != nil {
		return err
	}
	launcherExists, err := fileExists(m.opts.WindowsLauncherPath)
	if err != nil {
		return err
	}
	if !installed && !launcherExists {
		return nil
	}

	var firstErr error
	if installed {
		_, _ = m.runner.Run(ctx, "schtasks", "/End", "/TN", m.taskName)
		if _, err := runCommand(ctx, m.runner, "schtasks", "/Delete", "/TN", m.taskName, "/F"); err != nil {
			firstErr = err
		}
	}
	if err := m.stopDaemonProcesses(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	if launcherExists {
		if err := os.Remove(m.opts.WindowsLauncherPath); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = fmt.Errorf("service: remove Windows launcher %q: %w", m.opts.WindowsLauncherPath, err)
		}
	}
	return firstErr
}

func (m *windowsManager) Start(ctx context.Context) error {
	if err := m.requireInstalled(ctx); err != nil {
		return err
	}
	_, err := runCommand(ctx, m.runner, "schtasks", "/Run", "/TN", m.taskName)
	return err
}

func (m *windowsManager) Stop(ctx context.Context) error {
	installed, err := m.taskExists(ctx)
	if err != nil {
		return err
	}
	if installed {
		_, _ = m.runner.Run(ctx, "schtasks", "/End", "/TN", m.taskName)
	}
	return m.stopDaemonProcesses(ctx)
}

func (m *windowsManager) Restart(ctx context.Context) error {
	if err := m.Stop(ctx); err != nil {
		return err
	}
	return m.Start(ctx)
}

func (m *windowsManager) Status(ctx context.Context) (ServiceStatus, error) {
	status := ServiceStatus{
		Platform:       PlatformWindows,
		DefinitionPath: m.taskName,
	}
	installed, err := m.taskExists(ctx)
	if err != nil {
		return status, err
	}
	status.Installed = installed
	status.Enabled = installed
	if !installed {
		status.State = "not-installed"
		return status, nil
	}

	pids, err := m.findDaemonPIDs(ctx)
	if err != nil {
		pids, err = m.findDaemonPIDsWithTasklist(ctx)
		if err != nil {
			status.State = "unknown"
			return status, err
		}
	}
	if len(pids) > 0 {
		status.Running = true
		status.State = "running"
		status.PID = pids[0]
	} else {
		status.State = "stopped"
	}
	return status, nil
}

func (m *windowsManager) requireInstalled(ctx context.Context) error {
	installed, err := m.taskExists(ctx)
	if err != nil {
		return err
	}
	if !installed {
		return fmt.Errorf("service: scheduled task %q is not installed", m.taskName)
	}
	return nil
}

func (m *windowsManager) taskExists(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	_, err := m.runner.Run(ctx, "schtasks", "/Query", "/TN", m.taskName)
	return err == nil, nil
}

func (m *windowsManager) findDaemonPIDs(ctx context.Context) ([]int, error) {
	target := strings.ReplaceAll(m.opts.BinaryPath, "'", "''")
	script := fmt.Sprintf(
		`$target = [System.IO.Path]::GetFullPath('%s'); Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -and ([System.IO.Path]::GetFullPath($_.ExecutablePath) -ieq $target) -and ($_.CommandLine -match '(^|\s)run(\s|$)') } | ForEach-Object { $_.ProcessId }`,
		target,
	)
	out, err := m.runner.Run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return nil, fmt.Errorf("service: inspect herdr-notice processes: %w", err)
	}
	return filterSelf(parsePIDLines(string(out))), nil
}

func (m *windowsManager) findDaemonPIDsWithTasklist(ctx context.Context) ([]int, error) {
	out, err := m.runner.Run(
		ctx,
		"tasklist",
		"/FI",
		"IMAGENAME eq "+filepath.Base(m.opts.BinaryPath),
		"/FO",
		"CSV",
		"/NH",
	)
	if err != nil {
		return nil, fmt.Errorf("service: list herdr-notice processes: %w", err)
	}
	return filterSelf(parseTasklistCSV(string(out))), nil
}

func (m *windowsManager) stopDaemonProcesses(ctx context.Context) error {
	pids, err := m.findDaemonPIDs(ctx)
	if err != nil {
		return err
	}
	for _, pid := range pids {
		if _, err := runCommand(ctx, m.runner, "taskkill", "/PID", strconv.Itoa(pid), "/T", "/F"); err != nil {
			remaining, checkErr := m.findDaemonPIDs(ctx)
			if checkErr == nil && !containsPID(remaining, pid) {
				continue
			}
			return err
		}
	}
	return nil
}

func filterSelf(pids []int) []int {
	self := os.Getpid()
	filtered := pids[:0]
	for _, pid := range pids {
		if pid != self {
			filtered = append(filtered, pid)
		}
	}
	return filtered
}

func containsPID(pids []int, target int) bool {
	for _, pid := range pids {
		if pid == target {
			return true
		}
	}
	return false
}
