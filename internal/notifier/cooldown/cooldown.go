package cooldown

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/herdr/herdr-notice/internal/notifier/bark"
	"github.com/herdr/herdr-notice/internal/notifytext"
)

const (
	// DefaultMaxPending bounds the number of distinct folded entries retained
	// per machine while notifications are buffered.
	DefaultMaxPending = 64

	UnknownHost = notifytext.UnknownHost

	defaultSummaryMaxLines = 3
	defaultSummaryMaxChars = 280

	maxLabelRunes     = 64
	maxTerminalRunes  = 48
	maxEntryTextRunes = 80
	titleMaxRunes     = 100
	subtitleMaxRunes  = 120
)

// Enqueuer is the downstream notifier surface.
type Enqueuer interface {
	Enqueue(bark.Notification) error
}

// Options configures a per-machine cooldown notifier.
type Options struct {
	// Cooldown is the minimum interval between notifications accepted for the
	// same machine. Zero disables buffering and passes every notification
	// through unchanged.
	Cooldown        time.Duration
	MaxPending      int // default DefaultMaxPending
	SummaryMaxLines int // default 3, at most 3
	SummaryMaxChars int // default 280
	DefaultMachine  string
	Logger          *slog.Logger
	Now             func() time.Time
}

// Notifier buffers notifications per source machine while its cooldown window
// is active and emits one aggregated notification when the window has elapsed
// and a new notification arrives. It never schedules automatic flush timers.
type Notifier struct {
	next   Enqueuer
	opts   Options
	now    func() time.Time
	logger *slog.Logger

	mu     sync.Mutex
	states map[string]*machineState
}

type machineState struct {
	mu         sync.Mutex
	lastSentAt time.Time
	pending    pendingBuffer
	seq        uint64
}

type pendingBuffer struct {
	entries []pendingEntry
	total   int
	omitted int
	seq     uint64
}

type pendingEntry struct {
	key          string
	terminal     string
	rawTerminal  string
	kind         string
	state        string
	label        string
	text         string
	level        bark.Level
	levelRank    int
	count        int
	lastSeenAt   time.Time
	repAt        time.Time
	seq          uint64
	repSeq       uint64
	notification bark.Notification
}

// New builds a cooldown notifier wrapping next.
func New(next Enqueuer, opts Options) (*Notifier, error) {
	if next == nil {
		return nil, errors.New("cooldown: next notifier must not be nil")
	}
	if opts.Cooldown < 0 {
		return nil, errors.New("cooldown: cooldown must not be negative")
	}
	if opts.MaxPending < 0 {
		return nil, errors.New("cooldown: max pending must not be negative")
	}
	if opts.MaxPending == 0 {
		opts.MaxPending = DefaultMaxPending
	}
	if opts.SummaryMaxLines < 0 || opts.SummaryMaxLines > 3 {
		return nil, errors.New("cooldown: summary max lines must be between 1 and 3")
	}
	if opts.SummaryMaxLines == 0 {
		opts.SummaryMaxLines = defaultSummaryMaxLines
	}
	if opts.SummaryMaxChars < 0 {
		return nil, errors.New("cooldown: summary max chars must not be negative")
	}
	if opts.SummaryMaxChars == 0 {
		opts.SummaryMaxChars = defaultSummaryMaxChars
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Notifier{
		next:   next,
		opts:   opts,
		now:    now,
		logger: logger,
		states: make(map[string]*machineState),
	}, nil
}

// Enqueue applies the per-machine cooldown. Notifications that arrive while a
// machine is cooling down are retained in memory; they are emitted together
// with the next notification that arrives once the window has elapsed.
func (n *Notifier) Enqueue(notification bark.Notification) error {
	if n.opts.Cooldown <= 0 {
		return n.next.Enqueue(notification)
	}

	machine, key := machineIdentity(notification, n.opts.DefaultMachine)
	state := n.stateFor(key)

	state.mu.Lock()
	defer state.mu.Unlock()

	now := n.now()

	windowOpen := state.lastSentAt.IsZero() || now.Sub(state.lastSentAt) >= n.opts.Cooldown
	if windowOpen && state.pending.empty() {
		if err := n.next.Enqueue(notification); err != nil {
			state.pending.add(machine, notification, now, n.opts.MaxPending)
			n.logger.Warn("notification cooldown send failed; buffered for retry",
				"machine", machine,
				"level", notification.Level,
				"error", err.Error(),
			)
			return err
		}
		state.lastSentAt = now
		return nil
	}

	state.pending.add(machine, notification, now, n.opts.MaxPending)
	if !windowOpen {
		n.logger.Debug("notification buffered during cooldown",
			"machine", machine,
			"level", notification.Level,
			"pending", state.pending.total,
		)
		return nil
	}

	total := state.pending.total
	omitted := state.pending.omitted
	batch := n.buildBatch(state, machine, now)
	if err := n.next.Enqueue(batch); err != nil {
		n.logger.Warn("notification batch send failed; retained for retry",
			"machine", machine,
			"total", total,
			"omitted", omitted,
			"error", err.Error(),
		)
		return err
	}
	state.lastSentAt = now
	state.pending.reset()
	n.logger.Info("notification batch enqueued",
		"machine", machine,
		"total", total,
		"omitted", omitted,
		"level", batch.Level,
	)
	return nil
}

func (n *Notifier) stateFor(key string) *machineState {
	n.mu.Lock()
	defer n.mu.Unlock()
	state := n.states[key]
	if state == nil {
		state = &machineState{}
		n.states[key] = state
	}
	return state
}

func machineIdentity(n bark.Notification, fallback string) (display, key string) {
	display = ""
	if n.Audit != nil {
		display = strings.TrimSpace(n.Audit.Machine)
	}
	if display == "" {
		display = strings.TrimSpace(fallback)
	}
	if display == "" {
		display = UnknownHost
	}
	return display, strings.ToLower(display)
}

func (b *pendingBuffer) empty() bool {
	return b.total == 0
}

func (b *pendingBuffer) reset() {
	b.entries = nil
	b.total = 0
	b.omitted = 0
}

func (b *pendingBuffer) add(machine string, n bark.Notification, arrival time.Time, maxPending int) {
	b.seq++
	b.total++
	entry := newPendingEntry(machine, n, arrival, b.seq)
	for i := range b.entries {
		if b.entries[i].key == entry.key {
			b.entries[i].merge(entry)
			return
		}
	}
	if len(b.entries) < maxPending {
		b.entries = append(b.entries, entry)
		return
	}
	worst := 0
	for i := 1; i < len(b.entries); i++ {
		if entryWorse(b.entries[i], b.entries[worst]) {
			worst = i
		}
	}
	if entryBetter(entry, b.entries[worst]) {
		b.omitted += b.entries[worst].count
		b.entries[worst] = entry
		return
	}
	b.omitted++
}

func newPendingEntry(machine string, n bark.Notification, arrival time.Time, seq uint64) pendingEntry {
	audit := n.Audit
	rawTerminal := ""
	kind := ""
	state := ""
	if audit != nil {
		rawTerminal = strings.TrimSpace(audit.Terminal)
		kind = strings.TrimSpace(audit.Kind)
		state = strings.TrimSpace(audit.State)
	}
	if rawTerminal == "" {
		rawTerminal = machine
	}
	terminal := notifytext.SanitizeShort(rawTerminal, maxTerminalRunes)
	if terminal == "" {
		terminal = notifytext.SanitizeShort(machine, maxTerminalRunes)
	}

	title := strings.TrimSpace(n.Title)
	if audit != nil && strings.TrimSpace(audit.Title) != "" {
		title = audit.Title
	}
	title = notifytext.SanitizeShort(title, titleMaxRunes)
	label := stripDeviceSuffix(title, machine)
	if label == "" {
		label = kindLabel(kind, state)
	}

	text := notifytext.SanitizeShort(n.Body, maxEntryTextRunes)
	level := n.Level
	if level == "" {
		level = bark.LevelActive
	}

	key := rawTerminal + "\x00" + kind + "\x00" + state
	if kind == "" && state == "" {
		key = rawTerminal + "\x00" + label + "\x00" + text
	}

	timestamp := arrival
	if audit != nil && !audit.Timestamp.IsZero() {
		timestamp = audit.Timestamp
	}

	compact := n
	compact.Level = level
	compact.Title = title
	compact.Subtitle = notifytext.SanitizeShort(n.Subtitle, subtitleMaxRunes)
	compact.Body = text
	if audit != nil {
		copied := *audit
		copied.Machine = strings.TrimSpace(audit.Machine)
		copied.Terminal = rawTerminal
		copied.Kind = kind
		copied.State = state
		copied.Title = title
		copied.TriggerReason = notifytext.SanitizeShort(audit.TriggerReason, 48)
		compact.Audit = &copied
	} else {
		compact.Audit = nil
	}

	return pendingEntry{
		key:          key,
		terminal:     terminal,
		rawTerminal:  rawTerminal,
		kind:         kind,
		state:        state,
		label:        label,
		text:         text,
		level:        level,
		levelRank:    rankLevel(level),
		count:        1,
		lastSeenAt:   timestamp,
		repAt:        timestamp,
		seq:          seq,
		repSeq:       seq,
		notification: compact,
	}
}

func (e *pendingEntry) merge(other pendingEntry) {
	e.count += other.count
	if other.lastSeenAt.After(e.lastSeenAt) {
		e.lastSeenAt = other.lastSeenAt
	}
	if other.seq > e.seq {
		e.seq = other.seq
	}
	better := other.levelRank > e.levelRank
	if other.levelRank == e.levelRank {
		if other.repAt.After(e.repAt) {
			better = true
		} else if other.repAt.Equal(e.repAt) && other.repSeq > e.repSeq {
			better = true
		}
	}
	if !better {
		return
	}
	e.rawTerminal = other.rawTerminal
	e.terminal = other.terminal
	e.kind = other.kind
	e.state = other.state
	e.label = other.label
	e.text = other.text
	e.level = other.level
	e.levelRank = other.levelRank
	e.repAt = other.repAt
	e.repSeq = other.repSeq
	e.notification = other.notification
}

func entryBetter(a, b pendingEntry) bool {
	if a.levelRank != b.levelRank {
		return a.levelRank > b.levelRank
	}
	if !a.lastSeenAt.Equal(b.lastSeenAt) {
		return a.lastSeenAt.After(b.lastSeenAt)
	}
	return a.seq > b.seq
}

func entryWorse(a, b pendingEntry) bool {
	return entryBetter(b, a)
}

func rankLevel(level bark.Level) int {
	switch level {
	case bark.LevelCritical:
		return 4
	case bark.LevelTimeSensitive:
		return 3
	case bark.LevelActive:
		return 2
	case bark.LevelPassive:
		return 1
	default:
		return 0
	}
}

func stripDeviceSuffix(title, machine string) string {
	title = notifytext.SanitizeShort(title, titleMaxRunes)
	if title == "" {
		return ""
	}
	device := notifytext.SanitizeShort(machine, 80)
	if device != "" {
		if suffix := " · " + device; strings.HasSuffix(title, suffix) {
			title = strings.TrimSuffix(title, suffix)
		} else if title == device {
			return ""
		}
	}
	return notifytext.SanitizeShort(title, maxLabelRunes)
}

func kindLabel(kind, state string) string {
	switch kind {
	case "main-done":
		return "✅ 主 Agent 完成"
	case "main-idle":
		return "✅ 主 Agent 空闲"
	case "blocked":
		switch state {
		case "blocked:permission":
			return "⛔ 需要授权"
		case "blocked:question":
			return "❓ 需要回答"
		case "blocked:auth":
			return "🔐 需要认证"
		default:
			return "⛔ 已阻塞"
		}
	case "error":
		return "❌ 出错"
	case "abnormal-exit":
		return "❌ 异常退出"
	case "lost":
		return "⚠️ 失联"
	case "stuck":
		return "⏳ 可能卡住"
	case "shell-done":
		return "✅ 终端完成"
	case "cooldown-batch":
		return "🔔 汇总"
	default:
		if kind != "" {
			return notifytext.SanitizeShort(kind, maxLabelRunes)
		}
		if state != "" {
			return notifytext.SanitizeShort(state, maxLabelRunes)
		}
		return "🔔 通知"
	}
}
