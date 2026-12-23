package engine

import (
	"context"
	"log/slog"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/notifytext"
)

const (
	LabelSubagent = "herdr.subagent"
	LabelNotice   = "herdr.notice"
	LabelAgent    = "herdr.agent"

	UnknownHost = notifytext.UnknownHost
)

// Role is the notification role assigned to a tracked terminal.
type Role string

const (
	RoleShell    Role = "shell"
	RoleMain     Role = "main"
	RoleSubagent Role = "subagent"

	// Compatibility aliases with more explicit names.
	RoleMainAgent = RoleMain
	RoleSubAgent  = RoleSubagent
)

// NoticePolicy is the per-terminal override read from the herdr.notice label.
type NoticePolicy string

const (
	PolicyDefault   NoticePolicy = "default"
	PolicyMute      NoticePolicy = "mute"
	PolicyStuckOnly NoticePolicy = "stuck-only"
	PolicyAll       NoticePolicy = "all"
)

// Stream is implemented by *hc.EventStream and by replay/fake streams in tests.
type Stream interface {
	Run(ctx context.Context, emit func(hc.StreamMessage) error) error
}

// Notifier is the engine-facing subset of bark.Notifier. Enqueue must be
// non-blocking; delivery retries remain the notifier's responsibility.
type Notifier interface {
	Enqueue(bark.Notification) error
}

// NotifierFunc adapts a function to Notifier.
type NotifierFunc func(bark.Notification) error

func (f NotifierFunc) Enqueue(n bark.Notification) error {
	return f(n)
}

// ScreenReader fetches a sanitized screen summary for a terminal. It is used
// for notification bodies and as a compatibility fallback for stuck-activity
// fingerprints. The default implementation calls hc.ReadScreenSummary with
// the configured hc binary.
type ScreenReader interface {
	ReadScreenSummary(ctx context.Context, terminal string) (string, error)
}

// ScreenSnapshotReader is an optional extension implemented by the production
// hc reader. Stuck-activity detection prefers a complete normalized screen
// snapshot so changes outside the notification summary still count as
// activity.
type ScreenSnapshotReader interface {
	ReadScreenSnapshot(ctx context.Context, terminal string) (string, error)
}

var (
	_ Stream               = (*hc.EventStream)(nil)
	_ Notifier             = (*bark.Client)(nil)
	_ ScreenReader         = (*hcScreenReader)(nil)
	_ ScreenSnapshotReader = (*hcScreenReader)(nil)
)

// ScreenReaderFunc adapts a function to ScreenReader.
type ScreenReaderFunc func(ctx context.Context, terminal string) (string, error)

func (f ScreenReaderFunc) ReadScreenSummary(ctx context.Context, terminal string) (string, error) {
	return f(ctx, terminal)
}

// Clock makes time and ticker behavior injectable for deterministic tests.
type Clock interface {
	Now() time.Time
	NewTicker(d time.Duration) Ticker
	AfterFunc(d time.Duration, f func()) Timer
}

// Ticker is the minimal ticker surface used by Engine.Run.
type Ticker interface {
	Chan() <-chan time.Time
	Stop()
}

// Timer is the minimal one-shot timer surface used for confirmation windows.
type Timer interface {
	Stop() bool
}

// Options configures an Engine.
type Options struct {
	Config   config.Config
	Stream   Stream
	Notifier Notifier

	// ScreenReader defaults to hc.ReadScreenSummary. Notification bodies invoke
	// it only when FetchScreenSummary is true and neither status.msg nor
	// status.title exists. Stuck detection invokes it on demand after timeout
	// and prefers ScreenSnapshotReader when the implementation provides it.
	ScreenReader       ScreenReader
	FetchScreenSummary bool

	// NotifyOnIdle enables active notifications for main-agent working -> idle.
	NotifyOnIdle bool

	// Icon is passed through to bark.Notification.Icon.
	Icon string

	Clock    Clock
	Hostname func() (string, error)
	Logger   *slog.Logger

	// StuckCheckInterval controls how often Run evaluates subagent stuck
	// fallback. Zero uses a 15 second interval.
	StuckCheckInterval time.Duration
}

// Snapshot is a point-in-time view of tracked terminals for CLI status output.
type Snapshot struct {
	Terminals []TerminalSnapshot `json:"terminals"`
}

// TerminalSnapshot exposes the tracked state, role, and notice policy of one
// terminal. Values are deep-copied by Engine.Snapshot.
type TerminalSnapshot struct {
	Address             string            `json:"address"`
	Machine             string            `json:"machine"`
	Remote              bool              `json:"remote"`
	Parent              string            `json:"parent,omitempty"`
	Labels              map[string]string `json:"labels,omitempty"`
	Title               string            `json:"title,omitempty"`
	Role                Role              `json:"role"`
	Policy              NoticePolicy      `json:"policy"`
	CurrentStatus       *hc.Status        `json:"current_status,omitempty"`
	LastStatus          *hc.Status        `json:"last_status,omitempty"`
	WorkingSince        *time.Time        `json:"working_since,omitempty"`
	DelegatedStartedAt  *time.Time        `json:"delegated_started_at,omitempty"`
	LastActivityAt      time.Time         `json:"last_activity_at"`
	Lifecycle           uint64            `json:"lifecycle"`
	Working             bool              `json:"working"`
	Terminated          bool              `json:"terminated"`
	AlreadyNotifiedDone bool              `json:"already_notified_done"`
	Stuck               bool              `json:"stuck"`
}
