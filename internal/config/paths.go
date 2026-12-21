package config

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	ConfigEnvVar = "HERDR_NOTICE_CONFIG"

	configDirName  = "herdr-notice"
	configFileName = "config.toml"
)

type pathContext struct {
	goos        string
	getenv      func(string) string
	userHomeDir func() (string, error)
	stat        func(string) (os.FileInfo, error)
}

func defaultPathContext() pathContext {
	return pathContext{
		goos:        runtime.GOOS,
		getenv:      os.Getenv,
		userHomeDir: os.UserHomeDir,
		stat:        os.Stat,
	}
}

// DefaultConfigPath returns the primary platform configuration path.
func DefaultConfigPath() (string, error) {
	return defaultPathContext().defaultMainPath()
}

// InitConfigPath returns the path init should write. It honors --config and
// HERDR_NOTICE_CONFIG, but on Windows always targets the APPDATA primary path
// instead of the compatibility path.
func InitConfigPath(explicit string) (string, error) {
	return defaultPathContext().initPath(explicit)
}

// ResolveConfigPath selects the configuration to load using:
// --config > HERDR_NOTICE_CONFIG > platform primary > Windows compatibility.
// An explicit path or environment override that does not exist is an error and
// never falls back to another path.
func ResolveConfigPath(explicit string) (string, error) {
	return defaultPathContext().resolve(explicit)
}

// LoadResolved resolves the path and loads it, returning the selected path.
func LoadResolved(explicit string) (Config, string, error) {
	path, err := ResolveConfigPath(explicit)
	if err != nil {
		return Config{}, "", err
	}
	cfg, err := Load(path)
	if err != nil {
		return Config{}, path, err
	}
	return cfg, path, nil
}

func (c pathContext) defaultMainPath() (string, error) {
	if c.goos == "windows" {
		appData := strings.TrimSpace(c.getenv("APPDATA"))
		if appData == "" {
			return "", errors.New("config: APPDATA is not set")
		}
		return joinForOS(c.goos, appData, configDirName, configFileName), nil
	}

	home, err := c.userHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: determine user home directory: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("config: user home directory is empty")
	}
	return joinForOS(c.goos, home, ".config", configDirName, configFileName), nil
}

func (c pathContext) windowsCompatPath() (string, error) {
	profile := strings.TrimSpace(c.getenv("USERPROFILE"))
	if profile == "" {
		home, err := c.userHomeDir()
		if err != nil {
			return "", fmt.Errorf("config: determine USERPROFILE: %w", err)
		}
		profile = strings.TrimSpace(home)
	}
	if profile == "" {
		return "", errors.New("config: USERPROFILE is not set")
	}
	return joinForOS(c.goos, profile, ".config", configDirName, configFileName), nil
}

func (c pathContext) initPath(explicit string) (string, error) {
	if explicit != "" {
		return cleanForOS(c.goos, explicit), nil
	}
	if env := strings.TrimSpace(c.getenv(ConfigEnvVar)); env != "" {
		return cleanForOS(c.goos, env), nil
	}
	return c.defaultMainPath()
}

func (c pathContext) resolve(explicit string) (string, error) {
	if explicit != "" {
		p := cleanForOS(c.goos, explicit)
		if err := c.requireFile(p, "explicit config path"); err != nil {
			return "", err
		}
		return p, nil
	}
	if env := strings.TrimSpace(c.getenv(ConfigEnvVar)); env != "" {
		p := cleanForOS(c.goos, env)
		if err := c.requireFile(p, ConfigEnvVar); err != nil {
			return "", err
		}
		return p, nil
	}

	mainPath, err := c.defaultMainPath()
	if err != nil {
		return "", err
	}
	if c.goos != "windows" {
		return mainPath, nil
	}

	exists, err := c.fileExists(mainPath)
	if err != nil {
		return "", fmt.Errorf("config: inspect %q: %w", mainPath, err)
	}
	if exists {
		return mainPath, nil
	}

	compatPath, err := c.windowsCompatPath()
	if err != nil {
		return mainPath, nil
	}
	compatExists, err := c.fileExists(compatPath)
	if err != nil {
		return "", fmt.Errorf("config: inspect %q: %w", compatPath, err)
	}
	if compatExists {
		return compatPath, nil
	}
	return mainPath, nil
}

func (c pathContext) requireFile(p, source string) error {
	exists, err := c.fileExists(p)
	if err != nil {
		return fmt.Errorf("config: inspect %s %q: %w", source, p, err)
	}
	if !exists {
		return fmt.Errorf("config: %s %q does not exist", source, p)
	}
	return nil
}

func (c pathContext) fileExists(p string) (bool, error) {
	info, err := c.stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info != nil && info.IsDir() {
		return false, fmt.Errorf("path is a directory")
	}
	return true, nil
}

func joinForOS(goos string, elems ...string) string {
	if goos == "windows" {
		parts := make([]string, 0, len(elems))
		for i, elem := range elems {
			if elem == "" {
				continue
			}
			elem = strings.ReplaceAll(elem, "/", `\`)
			if i == 0 {
				elem = strings.TrimRight(elem, `\/`)
			} else {
				elem = strings.Trim(elem, `\/`)
			}
			parts = append(parts, elem)
		}
		return strings.Join(parts, `\`)
	}
	return path.Join(elems...)
}

func cleanForOS(goos, p string) string {
	if goos == runtime.GOOS {
		return filepath.Clean(p)
	}
	if goos == "windows" {
		return strings.ReplaceAll(p, "/", `\`)
	}
	return path.Clean(p)
}
