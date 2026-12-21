// Package service manages user-level herdr-notice autostart definitions.
package service

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

const (
	ServiceName     = "herdr-notice"
	SystemdUnitName = "herdr-notice.service"
	LaunchdLabel    = "com.herdr.notice"
	WindowsTaskName = "herdr-notice"
)

// ErrUnsupported is returned when a platform has no service adapter.
var ErrUnsupported = errors.New("service: platform is not supported")

// Platform identifies the operating system service backend.
type Platform string

const (
	PlatformLinux   Platform = "linux"
	PlatformDarwin  Platform = "darwin"
	PlatformWindows Platform = "windows"
)

func (p Platform) String() string {
	return string(p)
}

// Options configures a platform service manager.
type Options struct {
	// BinaryPath is the absolute path to the herdr-notice executable. It
	// defaults to the currently running executable.
	BinaryPath string
	// ConfigPath is the absolute path to config.toml. It defaults to the
	// platform configuration path documented by internal/config.
	ConfigPath string
	// WorkDir is the daemon working directory. It defaults to HomeDir.
	WorkDir string
	// LogDir receives launchd and Windows helper logs. It defaults to a
	// platform-specific user log directory.
	LogDir string
	// HomeDir overrides the user home directory used to locate service files.
	// It defaults to os.UserHomeDir.
	HomeDir string
	// UserName is the account used for Linux linger checks and Windows task
	// triggers. It defaults to the current user.
	UserName string
	// WindowsLauncherPath overrides the generated run-hidden.vbs path.
	WindowsLauncherPath string
	// Output receives actionable hints such as loginctl enable-linger. It
	// defaults to os.Stderr.
	Output io.Writer
}

// ServiceStatus describes the installed and running state of the service.
type ServiceStatus struct {
	Platform       Platform `json:"platform"`
	Installed      bool     `json:"installed"`
	Enabled        bool     `json:"enabled"`
	Running        bool     `json:"running"`
	State          string   `json:"state"`
	DefinitionPath string   `json:"definitionPath,omitempty"`
	PID            int      `json:"pid,omitempty"`
	Hints          []string `json:"hints,omitempty"`
}

// Manager provides the common user-level service lifecycle across platforms.
type Manager interface {
	Install(ctx context.Context) error
	Uninstall(ctx context.Context) error
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Restart(ctx context.Context) error
	Status(ctx context.Context) (ServiceStatus, error)
	Platform() Platform
}

// NewManager returns the service manager for the current operating system.
func NewManager(opts Options) (Manager, error) {
	return newPlatformManager(opts)
}

type commandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execCommandRunner struct{}

func (execCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func runCommand(ctx context.Context, runner commandRunner, name string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	out, err := runner.Run(ctx, name, args...)
	text := strings.TrimSpace(string(out))
	if err != nil {
		command := formatCommand(name, args)
		if text == "" {
			return "", fmt.Errorf("service: %s: %w", command, err)
		}
		return "", fmt.Errorf("service: %s: %w: %s", command, err, text)
	}
	return text, nil
}

func formatCommand(name string, args []string) string {
	if len(args) == 0 {
		return name
	}
	return name + " " + strings.Join(args, " ")
}

func resolveHome(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return absolutePath("HomeDir", explicit)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("service: determine user home directory: %w", err)
	}
	return absolutePath("HomeDir", home)
}

func absolutePath(field, value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("service: %s is empty", field)
	}
	if err := validateText(field, value); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("service: resolve %s %q: %w", field, value, err)
	}
	return filepath.Clean(abs), nil
}

func validateText(field, value string) error {
	for _, r := range value {
		if r == 0 || unicode.IsControl(r) {
			return fmt.Errorf("service: %s contains a control character", field)
		}
	}
	return nil
}

func currentUserName() string {
	if current, err := user.Current(); err == nil {
		if name := strings.TrimSpace(current.Username); name != "" {
			return name
		}
	}
	for _, key := range []string{"USER", "USERNAME"} {
		if name := strings.TrimSpace(os.Getenv(key)); name != "" {
			return name
		}
	}
	return ""
}

func finalizeOptions(opts Options) (Options, error) {
	home, err := resolveHome(opts.HomeDir)
	if err != nil {
		return Options{}, err
	}
	opts.HomeDir = home

	if strings.TrimSpace(opts.BinaryPath) == "" {
		exe, err := os.Executable()
		if err != nil {
			return Options{}, fmt.Errorf("service: determine executable path: %w", err)
		}
		opts.BinaryPath = exe
	}
	if strings.TrimSpace(opts.WorkDir) == "" {
		opts.WorkDir = home
	}

	required := []struct {
		field string
		value *string
	}{
		{"BinaryPath", &opts.BinaryPath},
		{"ConfigPath", &opts.ConfigPath},
		{"WorkDir", &opts.WorkDir},
		{"LogDir", &opts.LogDir},
	}
	for _, item := range required {
		abs, err := absolutePath(item.field, *item.value)
		if err != nil {
			return Options{}, err
		}
		*item.value = abs
	}

	if strings.TrimSpace(opts.WindowsLauncherPath) != "" {
		abs, err := absolutePath("WindowsLauncherPath", opts.WindowsLauncherPath)
		if err != nil {
			return Options{}, err
		}
		opts.WindowsLauncherPath = abs
	}
	if err := validateText("UserName", opts.UserName); err != nil {
		return Options{}, err
	}
	if opts.Output == nil {
		opts.Output = os.Stderr
	}
	return opts, nil
}

func fileExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("service: inspect %q: %w", path, err)
	}
	if info.IsDir() {
		return false, fmt.Errorf("service: %q is a directory", path)
	}
	return true, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("service: create directory %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("service: create temporary file for %q: %w", path, err)
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("service: set permissions on temporary file for %q: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("service: write temporary file for %q: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("service: sync temporary file for %q: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("service: close temporary file for %q: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("service: replace %q: %w", path, err)
	}
	renamed = true
	return nil
}

func parseKeyValues(output string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return values
}

func parseLaunchctlPrint(output string) (string, int) {
	state := ""
	pid := 0
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "state":
			state = strings.TrimSpace(value)
		case "pid":
			if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && parsed > 0 {
				pid = parsed
			}
		}
	}
	return state, pid
}

func parsePIDLines(output string) []int {
	var pids []int
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(line)
		if err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func parseTasklistCSV(output string) []int {
	reader := csv.NewReader(strings.NewReader(output))
	reader.FieldsPerRecord = -1
	var pids []int
	for {
		record, err := reader.Read()
		if err != nil {
			break
		}
		if len(record) < 2 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(record[1]))
		if err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}
