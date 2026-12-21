//go:build darwin

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type darwinManager struct {
	opts      Options
	runner    commandRunner
	plistPath string
	uid       int
}

func newPlatformManager(opts Options) (Manager, error) {
	return newDarwinManager(opts, execCommandRunner{})
}

func newDarwinManager(opts Options, runner commandRunner) (*darwinManager, error) {
	prepared, err := prepareDarwinOptions(opts)
	if err != nil {
		return nil, err
	}
	if runner == nil {
		runner = execCommandRunner{}
	}
	return &darwinManager{
		opts:      prepared,
		runner:    runner,
		plistPath: filepath.Join(prepared.HomeDir, "Library", "LaunchAgents", LaunchdLabel+".plist"),
		uid:       os.Getuid(),
	}, nil
}

func prepareDarwinOptions(opts Options) (Options, error) {
	home, err := resolveHome(opts.HomeDir)
	if err != nil {
		return Options{}, err
	}
	opts.HomeDir = home
	if strings.TrimSpace(opts.ConfigPath) == "" {
		opts.ConfigPath = filepath.Join(home, ".config", "herdr-notice", "config.toml")
	}
	if strings.TrimSpace(opts.LogDir) == "" {
		opts.LogDir = filepath.Join(home, "Library", "Logs", "herdr-notice")
	}
	return finalizeOptions(opts)
}

func (m *darwinManager) Platform() Platform {
	return PlatformDarwin
}

func (m *darwinManager) Install(ctx context.Context) error {
	plist, err := RenderLaunchdPlist(m.opts)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.opts.LogDir, 0o700); err != nil {
		return fmt.Errorf("service: create launchd log directory %q: %w", m.opts.LogDir, err)
	}
	if err := writeFileAtomic(m.plistPath, []byte(plist), 0o644); err != nil {
		return err
	}

	if m.isLoaded(ctx) {
		if _, err := runCommand(ctx, m.runner, "launchctl", "bootout", m.target()); err != nil {
			return err
		}
	}
	if _, err := runCommand(ctx, m.runner, "launchctl", "bootstrap", m.domain(), m.plistPath); err != nil {
		return err
	}
	if _, err := runCommand(ctx, m.runner, "launchctl", "kickstart", m.target()); err != nil {
		return err
	}
	return nil
}

func (m *darwinManager) Uninstall(ctx context.Context) error {
	exists, err := fileExists(m.plistPath)
	if err != nil {
		return err
	}
	loaded := m.isLoaded(ctx)
	if !exists && !loaded {
		return nil
	}

	var firstErr error
	if loaded {
		if _, err := runCommand(ctx, m.runner, "launchctl", "bootout", m.target()); err != nil {
			firstErr = err
		}
	}
	if exists {
		if err := os.Remove(m.plistPath); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = fmt.Errorf("service: remove launchd plist %q: %w", m.plistPath, err)
		}
	}
	return firstErr
}

func (m *darwinManager) Start(ctx context.Context) error {
	if err := m.requireInstalled(); err != nil {
		return err
	}
	if !m.isLoaded(ctx) {
		if _, err := runCommand(ctx, m.runner, "launchctl", "bootstrap", m.domain(), m.plistPath); err != nil {
			return err
		}
	}
	_, err := runCommand(ctx, m.runner, "launchctl", "kickstart", m.target())
	return err
}

func (m *darwinManager) Stop(ctx context.Context) error {
	if !m.isLoaded(ctx) {
		return nil
	}
	_, err := runCommand(ctx, m.runner, "launchctl", "bootout", m.target())
	return err
}

func (m *darwinManager) Restart(ctx context.Context) error {
	if err := m.requireInstalled(); err != nil {
		return err
	}
	if !m.isLoaded(ctx) {
		if _, err := runCommand(ctx, m.runner, "launchctl", "bootstrap", m.domain(), m.plistPath); err != nil {
			return err
		}
		_, err := runCommand(ctx, m.runner, "launchctl", "kickstart", m.target())
		return err
	}
	_, err := runCommand(ctx, m.runner, "launchctl", "kickstart", "-k", m.target())
	return err
}

func (m *darwinManager) Status(ctx context.Context) (ServiceStatus, error) {
	status := ServiceStatus{
		Platform:       PlatformDarwin,
		DefinitionPath: m.plistPath,
	}
	exists, err := fileExists(m.plistPath)
	if err != nil {
		return status, err
	}
	if !exists {
		status.State = "not-installed"
		return status, nil
	}
	status.Installed = true
	status.Enabled = true

	out, err := m.runner.Run(ctx, "launchctl", "print", m.target())
	if err != nil {
		status.State = "not-loaded"
		return status, nil
	}
	state, pid := parseLaunchctlPrint(string(out))
	status.PID = pid
	status.Running = state == "running" || pid > 0
	switch {
	case state != "":
		status.State = state
	case status.Running:
		status.State = "running"
	default:
		status.State = "loaded"
	}
	return status, nil
}

func (m *darwinManager) requireInstalled() error {
	exists, err := fileExists(m.plistPath)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("service: LaunchAgent %s is not installed (%s)", LaunchdLabel, m.plistPath)
	}
	return nil
}

func (m *darwinManager) isLoaded(ctx context.Context) bool {
	if err := ctx.Err(); err != nil {
		return false
	}
	_, err := m.runner.Run(ctx, "launchctl", "print", m.target())
	return err == nil
}

func (m *darwinManager) domain() string {
	return fmt.Sprintf("gui/%d", m.uid)
}

func (m *darwinManager) target() string {
	return fmt.Sprintf("gui/%d/%s", m.uid, LaunchdLabel)
}
