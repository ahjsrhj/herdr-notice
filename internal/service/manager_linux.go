//go:build linux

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

type linuxManager struct {
	opts     Options
	runner   commandRunner
	unitPath string
}

func newPlatformManager(opts Options) (Manager, error) {
	return newLinuxManager(opts, execCommandRunner{})
}

func newLinuxManager(opts Options, runner commandRunner) (*linuxManager, error) {
	prepared, err := prepareLinuxOptions(opts)
	if err != nil {
		return nil, err
	}
	if runner == nil {
		runner = execCommandRunner{}
	}
	return &linuxManager{
		opts:     prepared,
		runner:   runner,
		unitPath: filepath.Join(prepared.HomeDir, ".config", "systemd", "user", SystemdUnitName),
	}, nil
}

func prepareLinuxOptions(opts Options) (Options, error) {
	home, err := resolveHome(opts.HomeDir)
	if err != nil {
		return Options{}, err
	}
	opts.HomeDir = home
	if strings.TrimSpace(opts.ConfigPath) == "" {
		opts.ConfigPath = filepath.Join(home, ".config", "herdr-notice", "config.toml")
	}
	if strings.TrimSpace(opts.LogDir) == "" {
		opts.LogDir = filepath.Join(home, ".local", "state", "herdr-notice")
	}
	if strings.TrimSpace(opts.UserName) == "" {
		opts.UserName = currentUserName()
	}
	return finalizeOptions(opts)
}

func (m *linuxManager) Platform() Platform {
	return PlatformLinux
}

func (m *linuxManager) Install(ctx context.Context) error {
	unit, err := RenderSystemdUnit(m.opts)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(m.unitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	if _, err := runCommand(ctx, m.runner, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if _, err := runCommand(ctx, m.runner, "systemctl", "--user", "enable", "--now", SystemdUnitName); err != nil {
		return err
	}
	m.maybeWarnLinger(ctx)
	return nil
}

func (m *linuxManager) Uninstall(ctx context.Context) error {
	exists, err := fileExists(m.unitPath)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}

	var firstErr error
	if _, err := runCommand(ctx, m.runner, "systemctl", "--user", "disable", "--now", SystemdUnitName); err != nil {
		firstErr = err
	}
	if err := os.Remove(m.unitPath); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
		firstErr = fmt.Errorf("service: remove systemd unit %q: %w", m.unitPath, err)
	}
	if _, err := runCommand(ctx, m.runner, "systemctl", "--user", "daemon-reload"); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (m *linuxManager) Start(ctx context.Context) error {
	if err := m.requireInstalled(); err != nil {
		return err
	}
	_, err := runCommand(ctx, m.runner, "systemctl", "--user", "start", SystemdUnitName)
	return err
}

func (m *linuxManager) Stop(ctx context.Context) error {
	exists, err := fileExists(m.unitPath)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	_, err = runCommand(ctx, m.runner, "systemctl", "--user", "stop", SystemdUnitName)
	return err
}

func (m *linuxManager) Restart(ctx context.Context) error {
	if err := m.requireInstalled(); err != nil {
		return err
	}
	_, err := runCommand(ctx, m.runner, "systemctl", "--user", "restart", SystemdUnitName)
	return err
}

func (m *linuxManager) Status(ctx context.Context) (ServiceStatus, error) {
	status := ServiceStatus{
		Platform:       PlatformLinux,
		DefinitionPath: m.unitPath,
	}
	exists, err := fileExists(m.unitPath)
	if err != nil {
		return status, err
	}
	if !exists {
		status.State = "not-installed"
		return status, nil
	}
	status.Installed = true

	output, err := runCommand(
		ctx,
		m.runner,
		"systemctl",
		"--user",
		"show",
		SystemdUnitName,
		"--property=ActiveState,UnitFileState,MainPID",
		"--no-pager",
	)
	if err != nil {
		status.State = "unknown"
		return status, err
	}

	properties := parseKeyValues(output)
	activeState := properties["ActiveState"]
	status.State = normalizeSystemdState(activeState)
	status.Enabled = isSystemdEnabled(properties["UnitFileState"])
	status.Running = activeState == "active" || activeState == "reloading"
	if pid, err := strconv.Atoi(strings.TrimSpace(properties["MainPID"])); err == nil && pid > 0 {
		status.PID = pid
	}
	if hint := m.lingerHint(ctx); hint != "" {
		status.Hints = append(status.Hints, hint)
	}
	return status, nil
}

func (m *linuxManager) requireInstalled() error {
	exists, err := fileExists(m.unitPath)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("service: %s is not installed (%s)", SystemdUnitName, m.unitPath)
	}
	return nil
}

func (m *linuxManager) maybeWarnLinger(ctx context.Context) {
	if hint := m.lingerHint(ctx); hint != "" {
		fmt.Fprintf(m.opts.Output, "warning: %s\n", hint)
	}
}

func (m *linuxManager) lingerHint(ctx context.Context) string {
	user := m.lingerUser()
	enabled, err := m.lingerEnabled(ctx, user)
	if err != nil {
		return fmt.Sprintf(
			"could not verify loginctl linger for %s; to run without an active login, run: loginctl enable-linger %s",
			user,
			user,
		)
	}
	if enabled {
		return ""
	}
	return fmt.Sprintf(
		"linger is not enabled for %s; to run without an active login, run: loginctl enable-linger %s",
		user,
		user,
	)
}

func (m *linuxManager) lingerUser() string {
	if name := strings.TrimSpace(m.opts.UserName); name != "" {
		return name
	}
	if name := currentUserName(); name != "" {
		return name
	}
	return strconv.Itoa(os.Getuid())
}

func (m *linuxManager) lingerEnabled(ctx context.Context, user string) (bool, error) {
	out, err := m.runner.Run(ctx, "loginctl", "show-user", user, "--property=Linger")
	if err != nil {
		return false, err
	}
	enabled, ok := parseLingerOutput(string(out))
	if !ok {
		return false, fmt.Errorf("service: unexpected loginctl output %q", strings.TrimSpace(string(out)))
	}
	return enabled, nil
}

func parseLingerOutput(output string) (enabled bool, ok bool) {
	text := strings.ToLower(strings.TrimSpace(output))
	switch {
	case text == "yes" || strings.Contains(text, "linger=yes"):
		return true, true
	case text == "no" || strings.Contains(text, "linger=no"):
		return false, true
	default:
		return false, false
	}
}

func normalizeSystemdState(activeState string) string {
	switch activeState {
	case "active":
		return "running"
	case "inactive", "deactivating":
		return "stopped"
	case "activating":
		return "starting"
	case "failed":
		return "failed"
	case "":
		return "unknown"
	default:
		return activeState
	}
}

func isSystemdEnabled(unitFileState string) bool {
	switch unitFileState {
	case "enabled", "enabled-runtime":
		return true
	default:
		return false
	}
}
