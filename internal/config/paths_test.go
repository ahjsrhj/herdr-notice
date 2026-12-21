package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name string
	dir  bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return 0o600 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.dir }
func (f fakeFileInfo) Sys() any           { return nil }

func testPathContext(goos string, env map[string]string, home string, existing map[string]bool) pathContext {
	return pathContext{
		goos: goos,
		getenv: func(key string) string {
			return env[key]
		},
		userHomeDir: func() (string, error) {
			if home == "" {
				return "", errors.New("no home")
			}
			return home, nil
		},
		stat: func(path string) (os.FileInfo, error) {
			if existing[path] {
				return fakeFileInfo{name: path}, nil
			}
			return nil, os.ErrNotExist
		},
	}
}

func TestDefaultConfigPathByPlatform(t *testing.T) {
	tests := []struct {
		name string
		ctx  pathContext
		want string
	}{
		{
			name: "linux",
			ctx:  testPathContext("linux", map[string]string{"APPDATA": `C:\ignored`}, "/home/alice", nil),
			want: "/home/alice/.config/herdr-notice/config.toml",
		},
		{
			name: "darwin",
			ctx:  testPathContext("darwin", nil, "/Users/alice", nil),
			want: "/Users/alice/.config/herdr-notice/config.toml",
		},
		{
			name: "windows",
			ctx:  testPathContext("windows", map[string]string{"APPDATA": `C:\Users\alice\AppData\Roaming`}, "", nil),
			want: `C:\Users\alice\AppData\Roaming\herdr-notice\config.toml`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.ctx.defaultMainPath()
			if err != nil {
				t.Fatalf("defaultMainPath() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("defaultMainPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveConfigPathPrecedence(t *testing.T) {
	winMain := `C:\Users\alice\AppData\Roaming\herdr-notice\config.toml`
	winCompat := `C:\Users\alice\.config\herdr-notice\config.toml`

	tests := []struct {
		name       string
		goos       string
		env        map[string]string
		home       string
		existing   map[string]bool
		explicit   string
		want       string
		wantErr    bool
		wantNoStat string
	}{
		{
			name:     "explicit wins over env and platform",
			goos:     "linux",
			env:      map[string]string{ConfigEnvVar: "/env.toml"},
			home:     "/home/alice",
			existing: map[string]bool{"/explicit.toml": true, "/env.toml": true},
			explicit: "/explicit.toml",
			want:     "/explicit.toml",
		},
		{
			name:     "env wins over platform",
			goos:     "linux",
			env:      map[string]string{ConfigEnvVar: "/env.toml"},
			home:     "/home/alice",
			existing: map[string]bool{"/env.toml": true},
			want:     "/env.toml",
		},
		{
			name:     "explicit missing does not fall back",
			goos:     "linux",
			env:      map[string]string{ConfigEnvVar: "/env.toml"},
			home:     "/home/alice",
			existing: map[string]bool{"/env.toml": true},
			explicit: "/missing.toml",
			wantErr:  true,
		},
		{
			name:     "env missing does not fall back",
			goos:     "linux",
			env:      map[string]string{ConfigEnvVar: "/missing.toml"},
			home:     "/home/alice",
			existing: map[string]bool{},
			wantErr:  true,
		},
		{
			name:     "linux ignores appdata and uses dot config",
			goos:     "linux",
			env:      map[string]string{"APPDATA": "/appdata"},
			home:     "/home/alice",
			existing: map[string]bool{"/home/alice/.config/herdr-notice/config.toml": true},
			want:     "/home/alice/.config/herdr-notice/config.toml",
		},
		{
			name:     "windows primary wins when both exist",
			goos:     "windows",
			env:      map[string]string{"APPDATA": `C:\Users\alice\AppData\Roaming`, "USERPROFILE": `C:\Users\alice`},
			existing: map[string]bool{winMain: true, winCompat: true},
			want:     winMain,
		},
		{
			name:     "windows compatibility path used when primary missing",
			goos:     "windows",
			env:      map[string]string{"APPDATA": `C:\Users\alice\AppData\Roaming`, "USERPROFILE": `C:\Users\alice`},
			existing: map[string]bool{winCompat: true},
			want:     winCompat,
		},
		{
			name:     "windows primary path returned when neither exists",
			goos:     "windows",
			env:      map[string]string{"APPDATA": `C:\Users\alice\AppData\Roaming`, "USERPROFILE": `C:\Users\alice`},
			existing: map[string]bool{},
			want:     winMain,
		},
		{
			name:     "windows explicit missing does not fall back to compatibility",
			goos:     "windows",
			env:      map[string]string{"APPDATA": `C:\Users\alice\AppData\Roaming`, "USERPROFILE": `C:\Users\alice`},
			existing: map[string]bool{winCompat: true},
			explicit: `C:\explicit.toml`,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testPathContext(tt.goos, tt.env, tt.home, tt.existing)
			got, err := ctx.resolve(tt.explicit)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolve() = %q, error = nil, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("resolve() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInitConfigPathAlwaysUsesWindowsPrimary(t *testing.T) {
	winMain := `C:\Users\alice\AppData\Roaming\herdr-notice\config.toml`
	winCompat := `C:\Users\alice\.config\herdr-notice\config.toml`
	ctx := testPathContext("windows", map[string]string{
		"APPDATA":     `C:\Users\alice\AppData\Roaming`,
		"USERPROFILE": `C:\Users\alice`,
	}, "", map[string]bool{winCompat: true})

	got, err := ctx.initPath("")
	if err != nil {
		t.Fatalf("initPath() error = %v", err)
	}
	if got != winMain {
		t.Fatalf("initPath() = %q, want primary %q", got, winMain)
	}

	got, err = ctx.initPath(`D:\custom.toml`)
	if err != nil {
		t.Fatalf("initPath(explicit) error = %v", err)
	}
	if got != `D:\custom.toml` {
		t.Fatalf("initPath(explicit) = %q", got)
	}
}

func TestResolveConfigPathWithRealFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	cfg := validConfig()
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	got, err := ResolveConfigPath(path)
	if err != nil {
		t.Fatalf("ResolveConfigPath() error = %v", err)
	}
	if got != path {
		t.Fatalf("ResolveConfigPath() = %q, want %q", got, path)
	}
	loaded, gotPath, err := LoadResolved(path)
	if err != nil {
		t.Fatalf("LoadResolved() error = %v", err)
	}
	if gotPath != path || loaded.Bark.Endpoints[0].DeviceKey != cfg.Bark.Endpoints[0].DeviceKey {
		t.Fatalf("LoadResolved() = %+v via %q", loaded, gotPath)
	}
	if _, err := ResolveConfigPath(filepath.Join(dir, "missing.toml")); err == nil {
		t.Fatal("ResolveConfigPath(missing) error = nil")
	}
}
