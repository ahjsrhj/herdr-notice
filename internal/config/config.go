package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

const (
	CurrentSchemaVersion = 1

	ScopeLocal = "local"
	ScopeAll   = "all"

	DefaultBarkServer = "https://api.day.app"
)

// Config is the on-disk configuration for herdr-notice.
type Config struct {
	SchemaVersion                       int                `toml:"schema_version"`
	MachineName                         string             `toml:"machine_name"`
	Scope                               string             `toml:"scope"`
	MinWorkingSeconds                   int                `toml:"min_working_seconds"`
	SubagentStuckTimeoutMinutes         int                `toml:"subagent_stuck_timeout_minutes"`
	StuckCooldownSeconds                int                `toml:"stuck_cooldown_seconds"`
	BlockedAuthConfirmationSeconds      int                `toml:"blocked_auth_confirmation_seconds"`
	SuppressMainDoneWithActiveSubagents bool               `toml:"suppress_main_done_with_active_subagents"`
	Machines                            MachinesConfig     `toml:"machines"`
	HC                                  HCConfig           `toml:"hc"`
	Notification                        NotificationConfig `toml:"notification"`
	Delivery                            DeliveryConfig     `toml:"delivery"`
	Bark                                BarkConfig         `toml:"bark"`
}

type MachinesConfig struct {
	Allow []string `toml:"allow"`
	Deny  []string `toml:"deny"`
}

type HCConfig struct {
	Binary                  string `toml:"binary"`
	HeartbeatTimeoutSeconds int    `toml:"heartbeat_timeout_seconds"`
	ReconnectInitialSeconds int    `toml:"reconnect_initial_seconds"`
	ReconnectMaxSeconds     int    `toml:"reconnect_max_seconds"`
	ReadLines               int    `toml:"read_lines"`
	ReadTimeoutSeconds      int    `toml:"read_timeout_seconds"`
	ReadMaxParallel         int    `toml:"read_max_parallel"`
}

type NotificationConfig struct {
	ActiveLevel     string `toml:"active_level"`
	UrgentLevel     string `toml:"urgent_level"`
	Sound           string `toml:"sound"`
	GroupPrefix     string `toml:"group_prefix"`
	CooldownSeconds int    `toml:"cooldown_seconds"`
	SummaryMaxLines int    `toml:"summary_max_lines"`
	SummaryMaxChars int    `toml:"summary_max_chars"`
}

type DeliveryConfig struct {
	TimeoutSeconds        int `toml:"timeout_seconds"`
	QueueCapacity         int `toml:"queue_capacity"`
	MaxAttempts           int `toml:"max_attempts"`
	InitialBackoffSeconds int `toml:"initial_backoff_seconds"`
	MaxBackoffSeconds     int `toml:"max_backoff_seconds"`
}

type BarkConfig struct {
	Endpoints []BarkEndpoint `toml:"endpoints"`
}

type BarkEndpoint struct {
	Name      string `toml:"name"`
	Server    string `toml:"server"`
	DeviceKey string `toml:"device_key"`
	Enabled   bool   `toml:"enabled"`
}

// ValidationError reports one invalid field without echoing sensitive values.
type ValidationError struct {
	Field   string
	Message string
}

func (e ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

// ValidationErrors aggregates all field validation failures.
type ValidationErrors struct {
	Errors []ValidationError
}

func (e *ValidationErrors) Error() string {
	if len(e.Errors) == 1 {
		return "config: " + e.Errors[0].Error()
	}
	parts := make([]string, 0, len(e.Errors))
	for _, err := range e.Errors {
		parts = append(parts, err.Error())
	}
	return "config validation failed:\n- " + strings.Join(parts, "\n- ")
}

func (e *ValidationErrors) Unwrap() []error {
	out := make([]error, 0, len(e.Errors))
	for _, err := range e.Errors {
		out = append(out, err)
	}
	return out
}

// DefaultConfig returns the documented defaults. Endpoints are intentionally
// empty because a valid runtime configuration needs at least one enabled key.
func DefaultConfig() Config {
	return Config{
		SchemaVersion:                       CurrentSchemaVersion,
		MachineName:                         "",
		Scope:                               ScopeLocal,
		MinWorkingSeconds:                   15,
		SubagentStuckTimeoutMinutes:         10,
		StuckCooldownSeconds:                300,
		BlockedAuthConfirmationSeconds:      10,
		SuppressMainDoneWithActiveSubagents: true,
		Machines: MachinesConfig{
			Allow: []string{},
			Deny:  []string{},
		},
		HC: HCConfig{
			Binary:                  "hc",
			HeartbeatTimeoutSeconds: 45,
			ReconnectInitialSeconds: 1,
			ReconnectMaxSeconds:     30,
			ReadLines:               15,
			ReadTimeoutSeconds:      2,
			ReadMaxParallel:         4,
		},
		Notification: NotificationConfig{
			ActiveLevel:     "active",
			UrgentLevel:     "timeSensitive",
			Sound:           "default",
			GroupPrefix:     "herdr-notice",
			CooldownSeconds: 60,
			SummaryMaxLines: 3,
			SummaryMaxChars: 280,
		},
		Delivery: DeliveryConfig{
			TimeoutSeconds:        10,
			QueueCapacity:         256,
			MaxAttempts:           8,
			InitialBackoffSeconds: 1,
			MaxBackoffSeconds:     60,
		},
		Bark: BarkConfig{
			Endpoints: []BarkEndpoint{},
		},
	}
}

// HCBin is a convenience accessor matching the hc_bin terminology used by
// callers; the TOML key is [hc] binary.
func (c Config) HCBin() string {
	return c.HC.Binary
}

// Load reads and validates a configuration file. It never falls back to a
// different path.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: read %q: %w", path, err)
	}
	return decode(data)
}

func decode(data []byte) (Config, error) {
	cfg := Config{
		SuppressMainDoneWithActiveSubagents: true,
		BlockedAuthConfirmationSeconds:      DefaultConfig().BlockedAuthConfirmationSeconds,
		Notification: NotificationConfig{
			CooldownSeconds: DefaultConfig().Notification.CooldownSeconds,
		},
	}
	md, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&cfg)
	if err != nil {
		return Config{}, fmt.Errorf("config: decode TOML: %w", err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, key := range undecoded {
			keys = append(keys, key.String())
		}
		return Config{}, fmt.Errorf("config: unknown field %q", strings.Join(keys, ", "))
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Save validates cfg and atomically writes it to path. On Unix the resulting
// file has mode 0600.
func Save(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return fmt.Errorf("config: encode TOML: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create directory %q: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".herdr-notice-config-*.tmp")
	if err != nil {
		return fmt.Errorf("config: create temporary file: %w", err)
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("config: set temporary file permissions: %w", err)
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("config: write temporary file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("config: sync temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: close temporary file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("config: replace %q: %w", path, err)
	}
	renamed = true

	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Validate checks all documented configuration constraints.
func (c Config) Validate() error {
	var errs []ValidationError
	add := func(field, format string, args ...any) {
		errs = append(errs, ValidationError{Field: field, Message: fmt.Sprintf(format, args...)})
	}

	if c.SchemaVersion != CurrentSchemaVersion {
		add("schema_version", "must be %d", CurrentSchemaVersion)
	}
	if c.Scope != ScopeLocal && c.Scope != ScopeAll {
		add("scope", "must be %q or %q", ScopeLocal, ScopeAll)
	}
	if c.MinWorkingSeconds < 0 {
		add("min_working_seconds", "must not be negative")
	}
	if c.SubagentStuckTimeoutMinutes < 0 {
		add("subagent_stuck_timeout_minutes", "must not be negative")
	}
	if c.StuckCooldownSeconds < 0 {
		add("stuck_cooldown_seconds", "must not be negative")
	}
	if c.BlockedAuthConfirmationSeconds < 0 {
		add("blocked_auth_confirmation_seconds", "must not be negative")
	}
	if containsControl(c.MachineName) {
		add("machine_name", "must not contain control characters")
	}

	for i, name := range c.Machines.Allow {
		if strings.TrimSpace(name) == "" {
			add(fmt.Sprintf("machines.allow[%d]", i), "must not be empty")
		} else if containsControl(name) {
			add(fmt.Sprintf("machines.allow[%d]", i), "must not contain control characters")
		}
	}
	for i, name := range c.Machines.Deny {
		if strings.TrimSpace(name) == "" {
			add(fmt.Sprintf("machines.deny[%d]", i), "must not be empty")
		} else if containsControl(name) {
			add(fmt.Sprintf("machines.deny[%d]", i), "must not contain control characters")
		}
	}

	if strings.TrimSpace(c.HC.Binary) == "" {
		add("hc.binary", "must not be empty")
	} else if containsControl(c.HC.Binary) {
		add("hc.binary", "must not contain control characters")
	}
	if c.HC.HeartbeatTimeoutSeconds <= 0 {
		add("hc.heartbeat_timeout_seconds", "must be greater than 0")
	}
	if c.HC.ReconnectInitialSeconds < 0 {
		add("hc.reconnect_initial_seconds", "must not be negative")
	}
	if c.HC.ReconnectMaxSeconds < 0 {
		add("hc.reconnect_max_seconds", "must not be negative")
	}
	if c.HC.ReconnectMaxSeconds < c.HC.ReconnectInitialSeconds {
		add("hc.reconnect_max_seconds", "must be greater than or equal to hc.reconnect_initial_seconds")
	}
	if c.HC.ReadLines <= 0 {
		add("hc.read_lines", "must be greater than 0")
	}
	if c.HC.ReadTimeoutSeconds <= 0 {
		add("hc.read_timeout_seconds", "must be greater than 0")
	}
	if c.HC.ReadMaxParallel <= 0 {
		add("hc.read_max_parallel", "must be greater than 0")
	}

	if !isBarkLevel(c.Notification.ActiveLevel) {
		add("notification.active_level", "must be one of active, timeSensitive, passive, critical")
	}
	if !isBarkLevel(c.Notification.UrgentLevel) {
		add("notification.urgent_level", "must be one of active, timeSensitive, passive, critical")
	}
	if containsControl(c.Notification.Sound) {
		add("notification.sound", "must not contain control characters")
	}
	if strings.TrimSpace(c.Notification.GroupPrefix) == "" {
		add("notification.group_prefix", "must not be empty")
	} else if containsControl(c.Notification.GroupPrefix) {
		add("notification.group_prefix", "must not contain control characters")
	}
	if c.Notification.CooldownSeconds < 0 {
		add("notification.cooldown_seconds", "must not be negative")
	}
	if c.Notification.SummaryMaxLines < 1 || c.Notification.SummaryMaxLines > 3 {
		add("notification.summary_max_lines", "must be between 1 and 3")
	}
	if c.Notification.SummaryMaxChars <= 0 {
		add("notification.summary_max_chars", "must be greater than 0")
	}

	if c.Delivery.TimeoutSeconds <= 0 {
		add("delivery.timeout_seconds", "must be greater than 0")
	}
	if c.Delivery.QueueCapacity < 1 {
		add("delivery.queue_capacity", "must be at least 1")
	}
	if c.Delivery.MaxAttempts < 1 {
		add("delivery.max_attempts", "must be at least 1")
	}
	if c.Delivery.InitialBackoffSeconds < 0 {
		add("delivery.initial_backoff_seconds", "must not be negative")
	}
	if c.Delivery.MaxBackoffSeconds < 0 {
		add("delivery.max_backoff_seconds", "must not be negative")
	}
	if c.Delivery.MaxBackoffSeconds < c.Delivery.InitialBackoffSeconds {
		add("delivery.max_backoff_seconds", "must be greater than or equal to delivery.initial_backoff_seconds")
	}

	enabledEndpoints := 0
	names := make(map[string]int, len(c.Bark.Endpoints))
	for i, ep := range c.Bark.Endpoints {
		prefix := fmt.Sprintf("bark.endpoints[%d]", i)
		if strings.TrimSpace(ep.Name) == "" {
			add(prefix+".name", "must not be empty")
		} else if containsControl(ep.Name) {
			add(prefix+".name", "must not contain control characters")
		} else if first, exists := names[ep.Name]; exists {
			add(prefix+".name", "duplicate endpoint name (first defined at bark.endpoints[%d])", first)
		} else {
			names[ep.Name] = i
		}

		if err := validateBarkServer(ep.Server); err != nil {
			add(prefix+".server", "%s", err.Error())
		}
		if err := validateDeviceKey(ep.DeviceKey); err != nil {
			add(prefix+".device_key", "%s", err.Error())
		}
		if ep.Enabled {
			enabledEndpoints++
		}
	}
	if enabledEndpoints == 0 {
		add("bark.endpoints", "at least one endpoint must be enabled")
	}

	if len(errs) == 0 {
		return nil
	}
	return &ValidationErrors{Errors: errs}
}

func isBarkLevel(level string) bool {
	switch level {
	case "active", "timeSensitive", "passive", "critical":
		return true
	default:
		return false
	}
}

func validateBarkServer(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("must not be empty")
	}
	if containsControl(raw) {
		return errors.New("must not contain control characters")
	}
	for _, r := range raw {
		if unicode.IsSpace(r) {
			return errors.New("must not contain whitespace")
		}
	}
	u, err := parseServerURL(raw)
	if err != nil {
		return err
	}
	if u.RawQuery != "" || u.ForceQuery {
		return errors.New("must not contain a query string")
	}
	if u.Fragment != "" {
		return errors.New("must not contain a fragment")
	}
	return nil
}

func validateDeviceKey(key string) error {
	if key == "" {
		return errors.New("must not be empty")
	}
	if strings.TrimSpace(key) != key {
		return errors.New("must not have leading or trailing whitespace")
	}
	for _, r := range key {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("must not contain whitespace or control characters")
		}
	}
	if strings.Contains(key, "://") || strings.ContainsAny(key, "/?#") {
		return errors.New("must be an API key, not a URL")
	}
	return nil
}

func containsControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
