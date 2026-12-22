package service

import (
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func templateOptions() Options {
	return Options{
		BinaryPath: "/home/alice/.local/bin/herdr-notice",
		ConfigPath: "/home/alice/.config/herdr-notice/config.toml",
		WorkDir:    "/home/alice",
		LogDir:     "/home/alice/.local/state/herdr-notice",
		HomeDir:    "/home/alice",
		UserName:   "alice",
	}
}

func assertWellFormedXML(t *testing.T, text string) {
	t.Helper()
	decoder := xml.NewDecoder(strings.NewReader(text))
	for {
		_, err := decoder.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("invalid XML: %v\n%s", err, text)
		}
	}
}

func TestRenderSystemdUnit(t *testing.T) {
	opts := templateOptions()
	unit, err := RenderSystemdUnit(opts)
	if err != nil {
		t.Fatalf("RenderSystemdUnit() error = %v", err)
	}
	for _, want := range []string{
		"[Unit]",
		"[Service]",
		"Type=simple",
		`Environment="PATH=/home/alice/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"`,
		"WorkingDirectory=/home/alice",
		"ExecStart=/home/alice/.local/bin/herdr-notice run --config /home/alice/.config/herdr-notice/config.toml",
		"Restart=on-failure",
		"RestartSec=5",
		"StandardOutput=journal",
		"StandardError=journal",
		"[Install]",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit missing %q:\n%s", want, unit)
		}
	}
}

func TestRenderSystemdUnitPathOrderAndDeduplication(t *testing.T) {
	tests := []struct {
		name       string
		binaryPath string
		want       []string
	}{
		{
			name:       "binary directory first",
			binaryPath: "/opt/herdr-notice/bin/herdr-notice",
			want: []string{
				"/opt/herdr-notice/bin",
				"/home/alice/.local/bin",
				"/usr/local/sbin",
				"/usr/local/bin",
				"/usr/sbin",
				"/usr/bin",
				"/sbin",
				"/bin",
			},
		},
		{
			name:       "deduplicates binary directory",
			binaryPath: "/usr/local/bin/herdr-notice",
			want: []string{
				"/usr/local/bin",
				"/home/alice/.local/bin",
				"/usr/local/sbin",
				"/usr/sbin",
				"/usr/bin",
				"/sbin",
				"/bin",
			},
		},
		{
			name:       "deduplicates home local bin",
			binaryPath: "/home/alice/.local/bin/herdr-notice",
			want: []string{
				"/home/alice/.local/bin",
				"/usr/local/sbin",
				"/usr/local/bin",
				"/usr/sbin",
				"/usr/bin",
				"/sbin",
				"/bin",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := templateOptions()
			opts.BinaryPath = tt.binaryPath
			unit, err := RenderSystemdUnit(opts)
			if err != nil {
				t.Fatalf("RenderSystemdUnit() error = %v", err)
			}
			pathValue, ok := systemdEnvironmentPath(unit)
			if !ok {
				t.Fatalf("systemd unit missing Environment PATH:\n%s", unit)
			}
			got := strings.Split(pathValue, ":")
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("PATH = %#v, want %#v", got, tt.want)
			}
			seen := make(map[string]struct{}, len(got))
			for _, entry := range got {
				if _, ok := seen[entry]; ok {
					t.Errorf("PATH contains duplicate entry %q: %#v", entry, got)
				}
				seen[entry] = struct{}{}
			}
		})
	}
}

func TestRenderSystemdUnitEscapesPathEnvironment(t *testing.T) {
	opts := templateOptions()
	opts.HomeDir = `/home/alice/100%$x`
	opts.BinaryPath = `/home/alice/A"B\C/100%$x/herdr-notice`
	opts.ConfigPath = `/home/alice/config.toml`
	opts.WorkDir = `/home/alice`

	unit, err := RenderSystemdUnit(opts)
	if err != nil {
		t.Fatalf("RenderSystemdUnit() error = %v", err)
	}
	want := `Environment="PATH=/home/alice/A\"B\\C/100%%$x:/home/alice/100%%$x/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"`
	if !strings.Contains(unit, want) {
		t.Fatalf("systemd unit missing escaped PATH %q:\n%s", want, unit)
	}
}

func systemdEnvironmentPath(unit string) (string, bool) {
	for _, line := range strings.Split(unit, "\n") {
		const prefix = `Environment="PATH=`
		if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, `"`) {
			return strings.TrimSuffix(strings.TrimPrefix(line, prefix), `"`), true
		}
	}
	return "", false
}

func TestRenderSystemdUnitEscapesArguments(t *testing.T) {
	opts := templateOptions()
	opts.BinaryPath = `/home/alice/My App/100%$x/herdr-notice`
	opts.ConfigPath = `/home/alice/My Config/100%$x.toml`
	opts.WorkDir = `/home/alice/My 100% Work`

	unit, err := RenderSystemdUnit(opts)
	if err != nil {
		t.Fatalf("RenderSystemdUnit() error = %v", err)
	}
	for _, want := range []string{
		`WorkingDirectory=/home/alice/My 100%% Work`,
		`ExecStart="/home/alice/My App/100%%$$x/herdr-notice" run --config "/home/alice/My Config/100%%$$x.toml"`,
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit missing %q:\n%s", want, unit)
		}
	}
}

func TestRenderSystemdUnitRejectsUnsafeInput(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Options)
	}{
		{
			name:   "newline in binary",
			mutate: func(opts *Options) { opts.BinaryPath = "/tmp/bin\nherdr-notice" },
		},
		{
			name:   "newline in config",
			mutate: func(opts *Options) { opts.ConfigPath = "/tmp/config\n.toml" },
		},
		{
			name:   "newline in workdir",
			mutate: func(opts *Options) { opts.WorkDir = "/tmp/work\n dir" },
		},
		{
			name:   "missing binary",
			mutate: func(opts *Options) { opts.BinaryPath = "" },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := templateOptions()
			tt.mutate(&opts)
			if _, err := RenderSystemdUnit(opts); err == nil {
				t.Fatal("RenderSystemdUnit() error = nil, want error")
			}
		})
	}
}

func TestRenderLaunchdPlist(t *testing.T) {
	opts := templateOptions()
	opts.BinaryPath = "/Users/alice/R&D/herdr-notice"
	opts.ConfigPath = "/Users/alice/My & Config/config.toml"
	opts.HomeDir = "/Users/alice"
	opts.WorkDir = "/Users/alice"
	opts.LogDir = "/Users/alice/Library/Logs/herdr-notice"

	plist, err := RenderLaunchdPlist(opts)
	if err != nil {
		t.Fatalf("RenderLaunchdPlist() error = %v", err)
	}
	for _, want := range []string{
		"<key>Label</key>",
		"<string>com.herdr.notice</string>",
		"<string>/Users/alice/R&amp;D/herdr-notice</string>",
		"<string>run</string>",
		"<string>--config</string>",
		"<string>/Users/alice/My &amp; Config/config.toml</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
		"<true/>",
		"/opt/homebrew/bin:/usr/local/bin:/Users/alice/.local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"<string>/Users/alice/Library/Logs/herdr-notice/stdout.log</string>",
		"<string>/Users/alice/Library/Logs/herdr-notice/stderr.log</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("launchd plist missing %q:\n%s", want, plist)
		}
	}
	assertWellFormedXML(t, plist)
}

func TestRenderLaunchdPlistDefaultsAndRejectsUnsafeInput(t *testing.T) {
	opts := templateOptions()
	opts.HomeDir = "/Users/alice"
	opts.LogDir = ""
	opts.WorkDir = ""
	plist, err := RenderLaunchdPlist(opts)
	if err != nil {
		t.Fatalf("RenderLaunchdPlist() error = %v", err)
	}
	if !strings.Contains(plist, "/Users/alice/Library/Logs/herdr-notice/stdout.log") {
		t.Fatalf("default log directory not used:\n%s", plist)
	}

	opts.BinaryPath = "/Users/alice/bin\n/herdr-notice"
	if _, err := RenderLaunchdPlist(opts); err == nil {
		t.Fatal("RenderLaunchdPlist() error = nil for newline path")
	}
}

func TestRenderWindowsTaskXML(t *testing.T) {
	opts := Options{
		BinaryPath:          `C:\Users\Alice\AppData\Local\herdr-notice\herdr-notice.exe`,
		ConfigPath:          `C:\Users\Alice\AppData\Roaming\herdr-notice\config.toml`,
		WorkDir:             `C:\Users\Alice\R&D`,
		LogDir:              `C:\Users\Alice\AppData\Local\herdr-notice\logs`,
		HomeDir:             `C:\Users\Alice`,
		UserName:            `DESKTOP-ABC\Alice`,
		WindowsLauncherPath: `C:\Users\Alice\AppData\Local\herdr-notice\run-hidden.vbs`,
	}
	taskXML, err := RenderWindowsTaskXML(opts)
	if err != nil {
		t.Fatalf("RenderWindowsTaskXML() error = %v", err)
	}
	for _, want := range []string{
		`<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">`,
		"<LogonTrigger>",
		"<UserId>DESKTOP-ABC\\Alice</UserId>",
		"<LogonType>InteractiveToken</LogonType>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<RestartOnFailure>",
		"<Interval>PT1M</Interval>",
		"<Command>wscript.exe</Command>",
		`<Arguments>//B //NoLogo "C:\Users\Alice\AppData\Local\herdr-notice\run-hidden.vbs"</Arguments>`,
		"<WorkingDirectory>C:\\Users\\Alice\\R&amp;D</WorkingDirectory>",
	} {
		if !strings.Contains(taskXML, want) {
			t.Errorf("Windows task XML missing %q:\n%s", want, taskXML)
		}
	}
	assertWellFormedXML(t, taskXML)
}

func TestRenderWindowsTaskXMLDefaultsAndRejectsUnsafeInput(t *testing.T) {
	opts := Options{
		BinaryPath: `C:\Users\Alice\AppData\Local\herdr-notice\herdr-notice.exe`,
		ConfigPath: `C:\Users\Alice\AppData\Roaming\herdr-notice\config.toml`,
		UserName:   `DESKTOP-ABC\Alice`,
	}
	taskXML, err := RenderWindowsTaskXML(opts)
	if err != nil {
		t.Fatalf("RenderWindowsTaskXML() error = %v", err)
	}
	if !strings.Contains(taskXML, `C:\Users\Alice\AppData\Local\herdr-notice\run-hidden.vbs`) {
		t.Fatalf("default launcher path not used:\n%s", taskXML)
	}
	if !strings.Contains(taskXML, `<WorkingDirectory>C:\Users\Alice\AppData\Local\herdr-notice</WorkingDirectory>`) {
		t.Fatalf("default work directory not used:\n%s", taskXML)
	}

	opts.WindowsLauncherPath = `C:\bad"path\run-hidden.vbs`
	if _, err := RenderWindowsTaskXML(opts); err == nil {
		t.Fatal("RenderWindowsTaskXML() error = nil for quoted launcher path")
	}
	opts.WindowsLauncherPath = ""
	opts.UserName = "Alice\nEvil"
	if _, err := RenderWindowsTaskXML(opts); err == nil {
		t.Fatal("RenderWindowsTaskXML() error = nil for newline user name")
	}
}

func TestRenderWindowsLauncherVBS(t *testing.T) {
	opts := Options{
		BinaryPath: `C:\Users\Alice\My App\herdr-notice.exe`,
		ConfigPath: `C:\Users\Alice\My Config\config.toml`,
		WorkDir:    `C:\Users\Alice\Work & Play`,
	}
	data, err := renderWindowsLauncherVBS(opts)
	if err != nil {
		t.Fatalf("renderWindowsLauncherVBS() error = %v", err)
	}
	script := decodeUTF16LEWithBOM(t, data)
	for _, want := range []string{
		"Option Explicit",
		`Set shell = CreateObject("WScript.Shell")`,
		`shell.CurrentDirectory = "C:\Users\Alice\Work & Play"`,
		`exitCode = shell.Run("""C:\Users\Alice\My App\herdr-notice.exe"" run --config ""C:\Users\Alice\My Config\config.toml""", 0, True)`,
		"WScript.Quit exitCode",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("VBS launcher missing %q:\n%s", want, script)
		}
	}

	opts.ConfigPath = `C:\bad"config.toml`
	if _, err := renderWindowsLauncherVBS(opts); err == nil {
		t.Fatal("renderWindowsLauncherVBS() error = nil for quoted path")
	}
}

func TestWindowsPathHelpers(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "windows file dir",
			got:  windowsDir(`C:\Users\Alice\herdr-notice.exe`),
			want: `C:\Users\Alice`,
		},
		{
			name: "windows root dir",
			got:  windowsDir(`C:\herdr-notice.exe`),
			want: `C:\`,
		},
		{
			name: "relative dir",
			got:  windowsDir(`herdr-notice.exe`),
			want: ".",
		},
		{
			name: "join windows path",
			got:  joinWindowsPath(`C:\Users\Alice`, "run-hidden.vbs"),
			want: `C:\Users\Alice\run-hidden.vbs`,
		},
		{
			name: "join windows root",
			got:  joinWindowsPath(`C:\`, "run-hidden.vbs"),
			want: `C:\run-hidden.vbs`,
		},
		{
			name: "join posix path",
			got:  joinWindowsPath("/usr/local/bin", "run-hidden.vbs"),
			want: "/usr/local/bin/run-hidden.vbs",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestParseHelpers(t *testing.T) {
	values := parseKeyValues("ActiveState=active\nUnitFileState=enabled\nMainPID=42\n")
	if values["ActiveState"] != "active" || values["UnitFileState"] != "enabled" || values["MainPID"] != "42" {
		t.Fatalf("parseKeyValues() = %#v", values)
	}

	state, pid := parseLaunchctlPrint("state = running\npid = 123\n")
	if state != "running" || pid != 123 {
		t.Fatalf("parseLaunchctlPrint() = %q, %d", state, pid)
	}

	pids := parsePIDLines("123\n\n456\nnot-a-pid\n0\n")
	if len(pids) != 2 || pids[0] != 123 || pids[1] != 456 {
		t.Fatalf("parsePIDLines() = %#v", pids)
	}

	pids = parseTasklistCSV("\"herdr-notice.exe\",\"1234\",\"Console\",\"1\",\"12,345 K\"\n")
	if len(pids) != 1 || pids[0] != 1234 {
		t.Fatalf("parseTasklistCSV() = %#v", pids)
	}
}

func TestFinalizeOptions(t *testing.T) {
	home := t.TempDir()
	opts, err := finalizeOptions(Options{
		HomeDir:    home,
		BinaryPath: filepath.Join(home, "bin", "herdr-notice"),
		ConfigPath: filepath.Join(home, "config.toml"),
		LogDir:     filepath.Join(home, "logs"),
		Output:     io.Discard,
	})
	if err != nil {
		t.Fatalf("finalizeOptions() error = %v", err)
	}
	if opts.WorkDir != home {
		t.Fatalf("WorkDir = %q, want %q", opts.WorkDir, home)
	}
	for name, path := range map[string]string{
		"BinaryPath": opts.BinaryPath,
		"ConfigPath": opts.ConfigPath,
		"LogDir":     opts.LogDir,
	} {
		if !filepath.IsAbs(path) {
			t.Errorf("%s = %q, want absolute path", name, path)
		}
	}
	if _, err := finalizeOptions(Options{HomeDir: home, BinaryPath: "/bin/x", LogDir: filepath.Join(home, "logs")}); err == nil {
		t.Fatal("finalizeOptions() error = nil without ConfigPath")
	}
	if _, err := finalizeOptions(Options{
		HomeDir:    home,
		BinaryPath: "/bin/x\nbad",
		ConfigPath: filepath.Join(home, "config.toml"),
		LogDir:     filepath.Join(home, "logs"),
	}); err == nil {
		t.Fatal("finalizeOptions() error = nil for newline path")
	}
	if info, err := os.Stat(home); err != nil || !info.IsDir() {
		t.Fatalf("temp home missing: %v", err)
	}
}
