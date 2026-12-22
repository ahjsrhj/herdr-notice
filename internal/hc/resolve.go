package hc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ResolveBinary resolves the hc executable to use. An explicit path containing
// a path separator is returned unchanged. A bare command name is first resolved
// through PATH; if that fails, common install directories are probed, including
// the current executable's directory and the user's local bin directory. On
// Windows, %LOCALAPPDATA%\herdr, %LOCALAPPDATA%\herdr-core, and
// %USERPROFILE%\.local\bin are also probed with .exe suffixes.
func ResolveBinary(configured string) (string, error) {
	return resolveBinary(configured, binaryResolveDeps{})
}

type binaryResolveDeps struct {
	goos       string
	lookPath   func(string) (string, error)
	executable func() (string, error)
	homeDir    func() (string, error)
	getenv     func(string) string
	stat       func(string) (os.FileInfo, error)
	systemDirs []string
}

func (d binaryResolveDeps) withDefaults() binaryResolveDeps {
	if d.goos == "" {
		d.goos = runtime.GOOS
	}
	if d.lookPath == nil {
		d.lookPath = exec.LookPath
	}
	if d.executable == nil {
		d.executable = os.Executable
	}
	if d.homeDir == nil {
		d.homeDir = os.UserHomeDir
	}
	if d.getenv == nil {
		d.getenv = os.Getenv
	}
	if d.stat == nil {
		d.stat = os.Stat
	}
	return d
}

func resolveBinary(configured string, deps binaryResolveDeps) (string, error) {
	deps = deps.withDefaults()

	name := strings.TrimSpace(configured)
	if name == "" {
		name = "hc"
	}
	if containsPathSeparator(name, deps.goos) {
		return name, nil
	}

	if found, err := deps.lookPath(name); err == nil && strings.TrimSpace(found) != "" {
		return found, nil
	}

	dirs := fallbackProbeDirs(deps)
	names := candidateBinaryNames(name, deps.goos)
	for _, dir := range dirs {
		for _, candidate := range names {
			path := filepath.Join(dir, candidate)
			if isExecutableFile(path, deps) {
				return path, nil
			}
		}
	}

	searched := strings.Join(dirs, ", ")
	if searched == "" {
		searched = "(no fallback directories)"
	}
	return "", fmt.Errorf(
		"hc: binary %q not found in PATH or common install directories (%s); install hc or set [hc].binary in config",
		name,
		searched,
	)
}

func fallbackProbeDirs(deps binaryResolveDeps) []string {
	dirs := make([]string, 0, 6)
	seen := make(map[string]struct{}, 6)
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		if _, ok := seen[dir]; ok {
			return
		}
		seen[dir] = struct{}{}
		dirs = append(dirs, dir)
	}

	if exe, err := deps.executable(); err == nil {
		if exe = strings.TrimSpace(exe); exe != "" {
			add(filepath.Dir(exe))
		}
	}

	if deps.goos == "windows" {
		if deps.systemDirs != nil {
			for _, dir := range deps.systemDirs {
				add(dir)
			}
			return dirs
		}
		localAppData := strings.TrimSpace(deps.getenv("LOCALAPPDATA"))
		if localAppData != "" {
			add(filepath.Join(localAppData, "herdr"))
			add(filepath.Join(localAppData, "herdr-core"))
		}
		profile := strings.TrimSpace(deps.getenv("USERPROFILE"))
		if profile == "" {
			if home, err := deps.homeDir(); err == nil {
				profile = strings.TrimSpace(home)
			}
		}
		if profile != "" {
			add(filepath.Join(profile, ".local", "bin"))
		}
		return dirs
	}

	home := ""
	if h, err := deps.homeDir(); err == nil {
		home = strings.TrimSpace(h)
	}
	if home == "" {
		home = strings.TrimSpace(deps.getenv("HOME"))
	}
	if home != "" {
		add(filepath.Join(home, ".local", "bin"))
	}
	if deps.systemDirs != nil {
		for _, dir := range deps.systemDirs {
			add(dir)
		}
	} else {
		add("/usr/local/bin")
		add("/opt/homebrew/bin")
	}
	return dirs
}

func containsPathSeparator(value, goos string) bool {
	if strings.ContainsRune(value, '/') {
		return true
	}
	return goos == "windows" && strings.ContainsRune(value, '\\')
}

func candidateBinaryNames(name, goos string) []string {
	if goos != "windows" {
		return []string{name}
	}
	if strings.EqualFold(filepath.Ext(name), ".exe") {
		return []string{name}
	}
	return []string{name + ".exe", name}
}

func isExecutableFile(path string, deps binaryResolveDeps) bool {
	info, err := deps.stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if deps.goos != "windows" && info.Mode().Perm()&0o111 == 0 {
		return false
	}
	return true
}
