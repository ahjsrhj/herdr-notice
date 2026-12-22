package hc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeTestExecutable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func missingLookPath(string) (string, error) {
	return "", exec.ErrNotFound
}

func TestResolveBinaryLookPath(t *testing.T) {
	var lookedUp string
	deps := binaryResolveDeps{
		goos: "linux",
		lookPath: func(name string) (string, error) {
			lookedUp = name
			return "/resolved/hc", nil
		},
	}

	got, err := resolveBinary("", deps)
	if err != nil {
		t.Fatalf("resolveBinary() error = %v", err)
	}
	if lookedUp != "hc" {
		t.Fatalf("LookPath name = %q, want hc", lookedUp)
	}
	if got != "/resolved/hc" {
		t.Fatalf("resolveBinary() = %q, want /resolved/hc", got)
	}

	deps.lookPath = func(name string) (string, error) {
		lookedUp = name
		return "/resolved/custom-hc", nil
	}
	got, err = resolveBinary("custom-hc", deps)
	if err != nil {
		t.Fatalf("resolveBinary(custom) error = %v", err)
	}
	if lookedUp != "custom-hc" || got != "/resolved/custom-hc" {
		t.Fatalf("resolveBinary(custom) = %q via %q", got, lookedUp)
	}
}

func TestResolveBinaryExplicitPath(t *testing.T) {
	lookupCalled := false
	deps := binaryResolveDeps{
		goos: "linux",
		lookPath: func(string) (string, error) {
			lookupCalled = true
			return "", errors.New("lookup should not be called")
		},
	}

	for _, configured := range []string{"/opt/hc/bin/hc", "./hc", "bin/hc"} {
		got, err := resolveBinary(configured, deps)
		if err != nil {
			t.Fatalf("resolveBinary(%q) error = %v", configured, err)
		}
		if got != configured {
			t.Fatalf("resolveBinary(%q) = %q", configured, got)
		}
	}

	deps.goos = "windows"
	got, err := resolveBinary(`C:\Tools\hc.exe`, deps)
	if err != nil {
		t.Fatalf("resolveBinary(windows path) error = %v", err)
	}
	if got != `C:\Tools\hc.exe` {
		t.Fatalf("resolveBinary(windows path) = %q", got)
	}
	if lookupCalled {
		t.Fatal("LookPath was called for an explicit path")
	}
}

func TestResolveBinaryFallbackUnix(t *testing.T) {
	t.Run("executable directory wins", func(t *testing.T) {
		exeDir := t.TempDir()
		home := t.TempDir()
		want := filepath.Join(exeDir, "hc")
		writeTestExecutable(t, want)
		writeTestExecutable(t, filepath.Join(home, ".local", "bin", "hc"))

		got, err := resolveBinary("hc", binaryResolveDeps{
			goos:       "linux",
			lookPath:   missingLookPath,
			executable: func() (string, error) { return filepath.Join(exeDir, "herdr-notice"), nil },
			homeDir:    func() (string, error) { return home, nil },
			systemDirs: []string{},
		})
		if err != nil {
			t.Fatalf("resolveBinary() error = %v", err)
		}
		if got != want {
			t.Fatalf("resolveBinary() = %q, want %q", got, want)
		}
	})

	t.Run("home local bin", func(t *testing.T) {
		home := t.TempDir()
		want := filepath.Join(home, ".local", "bin", "hc")
		writeTestExecutable(t, want)

		got, err := resolveBinary("", binaryResolveDeps{
			goos:       "linux",
			lookPath:   missingLookPath,
			executable: func() (string, error) { return filepath.Join(t.TempDir(), "herdr-notice"), nil },
			homeDir:    func() (string, error) { return home, nil },
			systemDirs: []string{},
		})
		if err != nil {
			t.Fatalf("resolveBinary() error = %v", err)
		}
		if got != want {
			t.Fatalf("resolveBinary() = %q, want %q", got, want)
		}
	})

	t.Run("system dirs in order", func(t *testing.T) {
		first := t.TempDir()
		second := t.TempDir()
		want := filepath.Join(second, "hc")
		writeTestExecutable(t, want)

		got, err := resolveBinary("hc", binaryResolveDeps{
			goos:       "linux",
			lookPath:   missingLookPath,
			executable: func() (string, error) { return filepath.Join(t.TempDir(), "herdr-notice"), nil },
			homeDir:    func() (string, error) { return t.TempDir(), nil },
			systemDirs: []string{first, second},
		})
		if err != nil {
			t.Fatalf("resolveBinary() error = %v", err)
		}
		if got != want {
			t.Fatalf("resolveBinary() = %q, want %q", got, want)
		}
	})
}

func TestResolveBinaryFallbackWindows(t *testing.T) {
	localAppData := t.TempDir()
	profile := t.TempDir()
	deps := binaryResolveDeps{
		goos:       "windows",
		lookPath:   missingLookPath,
		executable: func() (string, error) { return filepath.Join(t.TempDir(), "herdr-notice.exe"), nil },
		homeDir:    func() (string, error) { return profile, nil },
		getenv: func(key string) string {
			switch key {
			case "LOCALAPPDATA":
				return localAppData
			case "USERPROFILE":
				return profile
			default:
				return ""
			}
		},
	}

	herdrPath := filepath.Join(localAppData, "herdr", "hc.exe")
	writeTestExecutable(t, herdrPath)
	got, err := resolveBinary("hc", deps)
	if err != nil {
		t.Fatalf("resolveBinary(herdr) error = %v", err)
	}
	if got != herdrPath {
		t.Fatalf("resolveBinary(herdr) = %q, want %q", got, herdrPath)
	}

	if err := os.Remove(herdrPath); err != nil {
		t.Fatal(err)
	}
	corePath := filepath.Join(localAppData, "herdr-core", "hc.exe")
	writeTestExecutable(t, corePath)
	got, err = resolveBinary("hc", deps)
	if err != nil {
		t.Fatalf("resolveBinary(herdr-core) error = %v", err)
	}
	if got != corePath {
		t.Fatalf("resolveBinary(herdr-core) = %q, want %q", got, corePath)
	}

	if err := os.Remove(corePath); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(profile, ".local", "bin", "hc.exe")
	writeTestExecutable(t, profilePath)
	got, err = resolveBinary("hc.exe", deps)
	if err != nil {
		t.Fatalf("resolveBinary(userprofile) error = %v", err)
	}
	if got != profilePath {
		t.Fatalf("resolveBinary(userprofile) = %q, want %q", got, profilePath)
	}
}

func TestResolveBinaryNotFound(t *testing.T) {
	_, err := resolveBinary("hc", binaryResolveDeps{
		goos:       "linux",
		lookPath:   missingLookPath,
		executable: func() (string, error) { return filepath.Join(t.TempDir(), "herdr-notice"), nil },
		homeDir:    func() (string, error) { return t.TempDir(), nil },
		systemDirs: []string{t.TempDir()},
	})
	if err == nil {
		t.Fatal("resolveBinary() error = nil, want not found error")
	}
	message := err.Error()
	for _, want := range []string{`"hc"`, "not found", "PATH", "[hc].binary"} {
		if !strings.Contains(message, want) {
			t.Errorf("error %q missing %q", message, want)
		}
	}
}

func TestResolveBinaryIgnoresNonExecutableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable bits are not used on Windows")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hc"), []byte("not executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := resolveBinary("hc", binaryResolveDeps{
		goos:       runtime.GOOS,
		lookPath:   missingLookPath,
		executable: func() (string, error) { return filepath.Join(t.TempDir(), "herdr-notice"), nil },
		homeDir:    func() (string, error) { return t.TempDir(), nil },
		systemDirs: []string{dir},
	})
	if err == nil {
		t.Fatal("resolveBinary() found a non-executable file")
	}
}

func TestResolveBinaryFallsBackWhenPATHMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", t.TempDir())

	name := "hc"
	if runtime.GOOS == "windows" {
		name = "hc.exe"
	}
	want := filepath.Join(home, ".local", "bin", name)
	writeTestExecutable(t, want)

	got, err := ResolveBinary("")
	if err != nil {
		t.Fatalf("ResolveBinary() error = %v", err)
	}
	if got != want {
		t.Fatalf("ResolveBinary() = %q, want %q", got, want)
	}
}
