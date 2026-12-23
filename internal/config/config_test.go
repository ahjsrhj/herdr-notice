package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func validConfig() Config {
	cfg := DefaultConfig()
	cfg.Bark.Endpoints = []BarkEndpoint{
		{
			Name:      "primary",
			Server:    DefaultBarkServer,
			DeviceKey: "test-device-key",
			Enabled:   true,
		},
	}
	return cfg
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1", cfg.SchemaVersion)
	}
	if cfg.Scope != ScopeLocal {
		t.Fatalf("Scope = %q, want %q", cfg.Scope, ScopeLocal)
	}
	if cfg.MinWorkingSeconds != 15 || cfg.SubagentStuckTimeoutMinutes != 10 || cfg.StuckCooldownSeconds != 300 {
		t.Fatalf("unexpected rule defaults: %+v", cfg)
	}
	if cfg.BlockedAuthConfirmationSeconds != 10 {
		t.Fatalf("BlockedAuthConfirmationSeconds = %d, want 10", cfg.BlockedAuthConfirmationSeconds)
	}
	if !cfg.SuppressMainDoneWithActiveSubagents {
		t.Fatal("SuppressMainDoneWithActiveSubagents = false, want true")
	}
	if cfg.HC.Binary != "hc" || cfg.HCBin() != "hc" {
		t.Fatalf("HC binary = %q / %q, want hc", cfg.HC.Binary, cfg.HCBin())
	}
	if cfg.HC.HeartbeatTimeoutSeconds != 45 || cfg.HC.ReconnectInitialSeconds != 1 || cfg.HC.ReconnectMaxSeconds != 30 {
		t.Fatalf("unexpected hc defaults: %+v", cfg.HC)
	}
	if cfg.HC.ReadLines != 15 || cfg.HC.ReadTimeoutSeconds != 2 || cfg.HC.ReadMaxParallel != 4 {
		t.Fatalf("unexpected read defaults: %+v", cfg.HC)
	}
	if cfg.Notification.ActiveLevel != "active" || cfg.Notification.UrgentLevel != "timeSensitive" {
		t.Fatalf("unexpected levels: %+v", cfg.Notification)
	}
	if cfg.Notification.Sound != "default" || cfg.Notification.GroupPrefix != "herdr-notice" {
		t.Fatalf("unexpected notification defaults: %+v", cfg.Notification)
	}
	if cfg.Notification.SummaryMaxLines != 3 || cfg.Notification.SummaryMaxChars != 280 {
		t.Fatalf("unexpected summary defaults: %+v", cfg.Notification)
	}
	if cfg.Notification.CooldownSeconds != 60 {
		t.Fatalf("Notification.CooldownSeconds = %d, want 60", cfg.Notification.CooldownSeconds)
	}
	if cfg.Delivery.TimeoutSeconds != 10 || cfg.Delivery.QueueCapacity != 256 || cfg.Delivery.MaxAttempts != 8 {
		t.Fatalf("unexpected delivery defaults: %+v", cfg.Delivery)
	}
	if cfg.Delivery.InitialBackoffSeconds != 1 || cfg.Delivery.MaxBackoffSeconds != 60 {
		t.Fatalf("unexpected backoff defaults: %+v", cfg.Delivery)
	}
	if len(cfg.Bark.Endpoints) != 0 {
		t.Fatalf("DefaultConfig endpoints = %d, want 0", len(cfg.Bark.Endpoints))
	}
}

func TestExampleConfigLoads(t *testing.T) {
	path := filepath.Join("..", "..", "configs", "config.example.toml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(example) error = %v", err)
	}
	if cfg.SchemaVersion != 1 || cfg.Scope != ScopeLocal {
		t.Fatalf("unexpected example config: %+v", cfg)
	}
	if cfg.BlockedAuthConfirmationSeconds != 10 {
		t.Fatalf("example blocked_auth_confirmation_seconds = %d, want 10", cfg.BlockedAuthConfirmationSeconds)
	}
	if !cfg.SuppressMainDoneWithActiveSubagents {
		t.Fatal("example suppress_main_done_with_active_subagents = false, want true")
	}
	if cfg.Notification.CooldownSeconds != 60 {
		t.Fatalf("example notification.cooldown_seconds = %d, want 60", cfg.Notification.CooldownSeconds)
	}
	if len(cfg.Bark.Endpoints) != 2 {
		t.Fatalf("example endpoints = %d, want 2", len(cfg.Bark.Endpoints))
	}
	if cfg.Bark.Endpoints[0].Name != "primary" || !cfg.Bark.Endpoints[0].Enabled {
		t.Fatalf("unexpected primary endpoint: %+v", cfg.Bark.Endpoints[0])
	}
	if cfg.Bark.Endpoints[1].Name != "self-hosted" || cfg.Bark.Endpoints[1].Enabled {
		t.Fatalf("unexpected self-hosted endpoint: %+v", cfg.Bark.Endpoints[1])
	}
}

func TestLoadLegacyConfigDefaultsSuppressMainDoneToTrue(t *testing.T) {
	text := `
schema_version = 1
scope = "local"
min_working_seconds = 15
subagent_stuck_timeout_minutes = 10
stuck_cooldown_seconds = 300

[hc]
binary = "hc"
heartbeat_timeout_seconds = 45
reconnect_initial_seconds = 1
reconnect_max_seconds = 30
read_lines = 15
read_timeout_seconds = 2
read_max_parallel = 4

[notification]
active_level = "active"
urgent_level = "timeSensitive"
group_prefix = "herdr-notice"
summary_max_lines = 3
summary_max_chars = 280

[delivery]
timeout_seconds = 10
queue_capacity = 256
max_attempts = 8
initial_backoff_seconds = 1
max_backoff_seconds = 60

[[bark.endpoints]]
name = "primary"
server = "https://api.day.app"
device_key = "key"
enabled = true
`
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.SuppressMainDoneWithActiveSubagents {
		t.Fatal("legacy config missing suppress_main_done_with_active_subagents loaded false, want true")
	}
	if cfg.BlockedAuthConfirmationSeconds != 10 {
		t.Fatalf("legacy config missing blocked_auth_confirmation_seconds loaded %d, want 10", cfg.BlockedAuthConfirmationSeconds)
	}
	if cfg.Notification.CooldownSeconds != 60 {
		t.Fatalf("legacy config missing notification.cooldown_seconds loaded %d, want 60", cfg.Notification.CooldownSeconds)
	}
}

func TestLoadNotificationCooldownExplicitZero(t *testing.T) {
	cfg := validConfig()
	cfg.Notification.CooldownSeconds = 0
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Notification.CooldownSeconds != 0 {
		t.Fatalf("notification.cooldown_seconds = %d, want explicit 0", got.Notification.CooldownSeconds)
	}
}

func TestLoadBlockedAuthConfirmationExplicitZero(t *testing.T) {
	cfg := validConfig()
	cfg.BlockedAuthConfirmationSeconds = 0
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.BlockedAuthConfirmationSeconds != 0 {
		t.Fatalf("blocked_auth_confirmation_seconds = %d, want explicit 0", got.BlockedAuthConfirmationSeconds)
	}
}

func TestLoadSuppressMainDoneWithActiveSubagentsFalse(t *testing.T) {
	cfg := validConfig()
	cfg.SuppressMainDoneWithActiveSubagents = false
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "suppress_main_done_with_active_subagents = false") {
		t.Fatalf("saved config does not contain explicit false value:\n%s", data)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.SuppressMainDoneWithActiveSubagents {
		t.Fatal("explicit false suppress_main_done_with_active_subagents loaded true")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.toml")
	want := validConfig()
	want.MachineName = "devbox"
	want.Scope = ScopeAll
	want.Machines.Allow = []string{"box", "devbox"}
	want.Machines.Deny = []string{"noisy"}
	want.Bark.Endpoints = append(want.Bark.Endpoints, BarkEndpoint{
		Name:      "self-hosted",
		Server:    "https://bark.example.com/bark",
		DeviceKey: "second-key",
		Enabled:   false,
	})

	if err := Save(path, want); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	text := string(data)
	for _, wantPart := range []string{"schema_version = 1", "[[bark.endpoints]]", `device_key = "test-device-key"`, `scope = "all"`} {
		if !strings.Contains(text, wantPart) {
			t.Errorf("saved config missing %q:\n%s", wantPart, text)
		}
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestSaveRejectsInvalidConfigWithoutClobbering(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := validConfig()
	cfg.Scope = "bogus"
	if err := Save(path, cfg); err == nil {
		t.Fatal("Save() error = nil, want validation error")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "original" {
		t.Fatalf("invalid save changed existing file to %q", got)
	}
}

func TestLoadStrictUnknownField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	text := `
schema_version = 1
scope = "local"
typo_field = true

[hc]
binary = "hc"

[[bark.endpoints]]
name = "primary"
server = "https://api.day.app"
device_key = "key"
enabled = true
`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() error = nil, want unknown field error")
	}
	if !strings.Contains(err.Error(), "typo_field") {
		t.Fatalf("error %q does not name unknown field", err)
	}
}

func TestLoadStrictUnknownNestedField(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		want  string
	}{
		{
			name:  "hc table",
			extra: "unknown_hc_field = 1\n",
			want:  "hc.unknown_hc_field",
		},
		{
			name:  "endpoint table",
			extra: "unknown_endpoint_field = true\n",
			want:  "bark.endpoints.unknown_endpoint_field",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var text string
			if tt.name == "hc table" {
				text = `
schema_version = 1
scope = "local"

[hc]
binary = "hc"
` + tt.extra + `
[[bark.endpoints]]
name = "primary"
server = "https://api.day.app"
device_key = "key"
enabled = true
`
			} else {
				text = `
schema_version = 1
scope = "local"

[hc]
binary = "hc"

[[bark.endpoints]]
name = "primary"
server = "https://api.day.app"
device_key = "key"
enabled = true
` + tt.extra
			}
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if err == nil {
				t.Fatal("Load() error = nil, want unknown field error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load() error = %v, want os.ErrNotExist", err)
	}
}

func TestLoadMalformedTOMLDoesNotLeakSecret(t *testing.T) {
	text := `
schema_version = 1
scope = "local"

[hc]
binary = "hc"

[[bark.endpoints]]
name = "primary"
server = "https://api.day.app"
device_key = "MALFORMED-SECRET-SENTINEL
enabled = true
`
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() error = nil, want parse error")
	}
	if strings.Contains(err.Error(), "MALFORMED-SECRET-SENTINEL") {
		t.Fatalf("parse error leaked device key: %v", err)
	}
}

func TestValidateInvalidCases(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*Config)
		wantPath string
		noSecret string
	}{
		{name: "schema version", mutate: func(c *Config) { c.SchemaVersion = 2 }, wantPath: "schema_version"},
		{name: "scope", mutate: func(c *Config) { c.Scope = "remote" }, wantPath: "scope"},
		{name: "negative working", mutate: func(c *Config) { c.MinWorkingSeconds = -1 }, wantPath: "min_working_seconds"},
		{name: "negative stuck timeout", mutate: func(c *Config) { c.SubagentStuckTimeoutMinutes = -1 }, wantPath: "subagent_stuck_timeout_minutes"},
		{name: "negative cooldown", mutate: func(c *Config) { c.StuckCooldownSeconds = -1 }, wantPath: "stuck_cooldown_seconds"},
		{name: "negative auth confirmation", mutate: func(c *Config) { c.BlockedAuthConfirmationSeconds = -1 }, wantPath: "blocked_auth_confirmation_seconds"},
		{name: "empty hc binary", mutate: func(c *Config) { c.HC.Binary = "" }, wantPath: "hc.binary"},
		{name: "zero heartbeat", mutate: func(c *Config) { c.HC.HeartbeatTimeoutSeconds = 0 }, wantPath: "hc.heartbeat_timeout_seconds"},
		{name: "negative reconnect initial", mutate: func(c *Config) { c.HC.ReconnectInitialSeconds = -1 }, wantPath: "hc.reconnect_initial_seconds"},
		{name: "reconnect max below initial", mutate: func(c *Config) { c.HC.ReconnectInitialSeconds = 5; c.HC.ReconnectMaxSeconds = 4 }, wantPath: "hc.reconnect_max_seconds"},
		{name: "zero read lines", mutate: func(c *Config) { c.HC.ReadLines = 0 }, wantPath: "hc.read_lines"},
		{name: "zero read timeout", mutate: func(c *Config) { c.HC.ReadTimeoutSeconds = 0 }, wantPath: "hc.read_timeout_seconds"},
		{name: "zero read parallel", mutate: func(c *Config) { c.HC.ReadMaxParallel = 0 }, wantPath: "hc.read_max_parallel"},
		{name: "invalid active level", mutate: func(c *Config) { c.Notification.ActiveLevel = "loud" }, wantPath: "notification.active_level"},
		{name: "invalid urgent level", mutate: func(c *Config) { c.Notification.UrgentLevel = "loud" }, wantPath: "notification.urgent_level"},
		{name: "empty group prefix", mutate: func(c *Config) { c.Notification.GroupPrefix = "" }, wantPath: "notification.group_prefix"},
		{name: "negative notification cooldown", mutate: func(c *Config) { c.Notification.CooldownSeconds = -1 }, wantPath: "notification.cooldown_seconds"},
		{name: "summary lines too low", mutate: func(c *Config) { c.Notification.SummaryMaxLines = 0 }, wantPath: "notification.summary_max_lines"},
		{name: "summary lines too high", mutate: func(c *Config) { c.Notification.SummaryMaxLines = 4 }, wantPath: "notification.summary_max_lines"},
		{name: "zero summary chars", mutate: func(c *Config) { c.Notification.SummaryMaxChars = 0 }, wantPath: "notification.summary_max_chars"},
		{name: "zero delivery timeout", mutate: func(c *Config) { c.Delivery.TimeoutSeconds = 0 }, wantPath: "delivery.timeout_seconds"},
		{name: "zero queue capacity", mutate: func(c *Config) { c.Delivery.QueueCapacity = 0 }, wantPath: "delivery.queue_capacity"},
		{name: "zero max attempts", mutate: func(c *Config) { c.Delivery.MaxAttempts = 0 }, wantPath: "delivery.max_attempts"},
		{name: "negative initial backoff", mutate: func(c *Config) { c.Delivery.InitialBackoffSeconds = -1 }, wantPath: "delivery.initial_backoff_seconds"},
		{name: "max backoff below initial", mutate: func(c *Config) { c.Delivery.InitialBackoffSeconds = 5; c.Delivery.MaxBackoffSeconds = 4 }, wantPath: "delivery.max_backoff_seconds"},
		{name: "no endpoints", mutate: func(c *Config) { c.Bark.Endpoints = nil }, wantPath: "bark.endpoints"},
		{name: "empty endpoint name", mutate: func(c *Config) { c.Bark.Endpoints[0].Name = " " }, wantPath: "bark.endpoints[0].name"},
		{
			name: "duplicate endpoint name",
			mutate: func(c *Config) {
				c.Bark.Endpoints = append(c.Bark.Endpoints, c.Bark.Endpoints[0])
			},
			wantPath: "bark.endpoints[1].name",
		},
		{name: "invalid server scheme", mutate: func(c *Config) { c.Bark.Endpoints[0].Server = "ftp://example.com" }, wantPath: "bark.endpoints[0].server"},
		{name: "server userinfo", mutate: func(c *Config) { c.Bark.Endpoints[0].Server = "https://user@example.com" }, wantPath: "bark.endpoints[0].server", noSecret: "user@"},
		{name: "server query", mutate: func(c *Config) { c.Bark.Endpoints[0].Server = "https://example.com?key=SECRET" }, wantPath: "bark.endpoints[0].server", noSecret: "SECRET"},
		{name: "empty device key", mutate: func(c *Config) { c.Bark.Endpoints[0].DeviceKey = "" }, wantPath: "bark.endpoints[0].device_key"},
		{name: "url as device key", mutate: func(c *Config) { c.Bark.Endpoints[0].DeviceKey = "https://api.day.app/TOPSECRET" }, wantPath: "bark.endpoints[0].device_key", noSecret: "TOPSECRET"},
		{
			name: "all endpoints disabled",
			mutate: func(c *Config) {
				c.Bark.Endpoints[0].Enabled = false
			},
			wantPath: "bark.endpoints",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.mutate(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("Validate() error = nil")
			}
			if !strings.Contains(err.Error(), tt.wantPath) {
				t.Fatalf("error %q does not contain field path %q", err, tt.wantPath)
			}
			if tt.noSecret != "" && strings.Contains(err.Error(), tt.noSecret) {
				t.Fatalf("error %q leaked sensitive value %q", err, tt.noSecret)
			}
		})
	}
}

func TestValidateCollectsMultipleErrors(t *testing.T) {
	cfg := validConfig()
	cfg.Scope = "bad"
	cfg.MinWorkingSeconds = -1
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() error = nil")
	}
	for _, field := range []string{"scope", "min_working_seconds"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error %q does not include %q", err, field)
		}
	}
}

func TestNormalizeBarkEndpoint(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		defaultBase string
		wantServer  string
		wantKey     string
		wantErr     bool
	}{
		{
			name:       "plain key uses official server",
			raw:        "abc123",
			wantServer: DefaultBarkServer,
			wantKey:    "abc123",
		},
		{
			name:       "official full url",
			raw:        "https://api.day.app/abc123",
			wantServer: DefaultBarkServer,
			wantKey:    "abc123",
		},
		{
			name:       "self hosted path prefix",
			raw:        "https://bark.example.com/bark/abc123/",
			wantServer: "https://bark.example.com/bark",
			wantKey:    "abc123",
		},
		{
			name:       "query and fragment removed",
			raw:        "http://localhost:8080/prefix/key123?x=1#frag",
			wantServer: "http://localhost:8080/prefix",
			wantKey:    "key123",
		},
		{
			name:       "multiple trailing slashes",
			raw:        "https://api.day.app/abc123///",
			wantServer: DefaultBarkServer,
			wantKey:    "abc123",
		},
		{
			name:        "plain key with custom default server",
			raw:         "abc123",
			defaultBase: "https://bark.example.com/prefix/",
			wantServer:  "https://bark.example.com/prefix",
			wantKey:     "abc123",
		},
		{name: "empty", raw: "", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://api.day.app/key", wantErr: true},
		{name: "userinfo", raw: "https://user@api.day.app/key", wantErr: true},
		{name: "missing key", raw: "https://api.day.app/", wantErr: true},
		{name: "plain key with slash", raw: "not/a/key", wantErr: true},
		{name: "encoded slash in key", raw: "https://api.day.app/a%2Fb", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				got BarkEndpoint
				err error
			)
			if tt.defaultBase != "" {
				got, err = NormalizeBarkEndpointWithServer(tt.raw, tt.defaultBase)
			} else {
				got, err = NormalizeBarkEndpoint(tt.raw)
			}
			if tt.wantErr {
				if err == nil {
					t.Fatalf("NormalizeBarkEndpoint(%q) error = nil, got %+v", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeBarkEndpoint(%q) error = %v", tt.raw, err)
			}
			if got.Server != tt.wantServer || got.DeviceKey != tt.wantKey || !got.Enabled {
				t.Fatalf("NormalizeBarkEndpoint(%q) = %+v, want server=%q key=%q enabled=true", tt.raw, got, tt.wantServer, tt.wantKey)
			}
		})
	}
}

func TestHTTPBarkServerIsAccepted(t *testing.T) {
	cfg := validConfig()
	cfg.Bark.Endpoints[0].Server = "http://localhost:8080/bark"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}
