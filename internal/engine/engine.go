package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/herdr/herdr-notice/internal/config"
	"github.com/herdr/herdr-notice/internal/hc"
	"github.com/herdr/herdr-notice/internal/notifier/bark"
)

// Engine tracks terminal state and turns hc stream messages into Bark
// notifications. All state transitions happen under mu; summary reads and
// notifier calls happen after the lock is released.
type Engine struct {
	cfg       config.Config
	stream    Stream
	notifier  Notifier
	clock     Clock
	logger    *slog.Logger
	localHost string

	scope         string
	allowMachines map[string]struct{}
	denyMachines  map[string]struct{}

	minWorking         time.Duration
	stuckTimeout       time.Duration
	stuckCooldown      time.Duration
	stuckCheckInterval time.Duration
	blockedAuthGrace   time.Duration

	screenReader                        ScreenReader
	fetchScreenSummary                  bool
	notifyOnIdle                        bool
	suppressMainDoneWithActiveSubagents bool
	readTimeout                         time.Duration
	readLines                           int
	readMaxParallel                     int

	activeLevel     bark.Level
	urgentLevel     bark.Level
	sound           string
	groupPrefix     string
	summaryMaxLines int
	summaryMaxChars int
	icon            string

	mu                    sync.Mutex
	terminals             map[string]*trackedTerminal
	summary               *summaryPool
	closed                bool
	pendingAuthDispatchWG sync.WaitGroup
	closeOnce             sync.Once
}

type trackedTerminal struct {
	key     string
	machine string
	remote  bool

	parent        string
	labels        map[string]string
	title         string
	cwd           string
	foregroundCwd string
	name          string
	turn          uint64

	createdMS  uint64
	reported   bool
	knownAgent bool

	currentStatus *hc.Status
	lastStatus    *hc.Status

	workingSince        *time.Time
	delegatedStartedAt  *time.Time
	cycleActive         bool
	cycleEligible       bool
	cycleEndedAt        time.Time
	alreadyNotifiedDone bool

	lastActivityAt time.Time
	lifecycle      uint64
	synthetic      bool
	terminated     bool
	observedState  string

	role   Role
	policy NoticePolicy

	stuckActive           bool
	stuckFingerprint      string
	stuckLastNotified     time.Time
	stuckProbeBaseline    string
	stuckProbeBaselineAt  time.Time
	stuckProbeSeq         uint64
	stuckProbeInFlight    bool
	stuckProbeUnavailable bool
	cooldowns             map[string]time.Time

	pendingBlockedAuth *pendingBlockedAuthNotification
}

type pendingBlockedAuthNotification struct {
	timer     Timer
	lifecycle uint64
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) NewTicker(d time.Duration) Ticker {
	if d <= 0 {
		d = time.Second
	}
	return &realTicker{ticker: time.NewTicker(d)}
}

func (realClock) AfterFunc(d time.Duration, f func()) Timer {
	return time.AfterFunc(d, f)
}

type realTicker struct {
	ticker *time.Ticker
}

func (t *realTicker) Chan() <-chan time.Time { return t.ticker.C }
func (t *realTicker) Stop()                  { t.ticker.Stop() }

type hcScreenReader struct {
	binary  string
	lines   int
	timeout time.Duration
}

func (r hcScreenReader) ReadScreenSummary(ctx context.Context, terminal string) (string, error) {
	return hc.ReadScreenSummaryWithOptions(ctx, r.binary, terminal, r.lines, hc.ReadOptions{
		Timeout: r.timeout,
	})
}

func (r hcScreenReader) ReadScreenSnapshot(ctx context.Context, terminal string) (string, error) {
	return hc.ReadScreenSnapshotWithOptions(ctx, r.binary, terminal, r.lines, hc.ReadOptions{
		Timeout: r.timeout,
	})
}

// NewHCScreenReader builds the production ScreenReader backed by `hc read`.
// It honors the configured hc binary, line count, and read timeout, and also
// implements ScreenSnapshotReader for full-screen stuck detection.
func NewHCScreenReader(cfg config.Config) ScreenReader {
	binary, lines, timeout := normalizedHCReadSettings(cfg)
	return hcScreenReader{binary: binary, lines: lines, timeout: timeout}
}

func normalizedHCReadSettings(cfg config.Config) (string, int, time.Duration) {
	binary := strings.TrimSpace(cfg.HC.Binary)
	if binary == "" {
		binary = "hc"
	}
	lines := cfg.HC.ReadLines
	if lines <= 0 {
		lines = hc.DefaultReadLines
	}
	timeout := time.Duration(cfg.HC.ReadTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = hc.DefaultReadTimeout
	}
	return binary, lines, timeout
}

// New builds an Engine. When Options.Stream is nil, New creates an
// hc.EventStream from Config.HC so callers can use Engine.Run directly.
func New(opts Options) (*Engine, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clock := opts.Clock
	if clock == nil {
		clock = realClock{}
	}

	cfg := opts.Config
	if reflect.DeepEqual(cfg, config.Config{}) {
		cfg = config.DefaultConfig()
	}
	scope := cfg.Scope
	if scope == "" {
		scope = config.ScopeLocal
	}
	if scope != config.ScopeLocal && scope != config.ScopeAll {
		return nil, fmt.Errorf("engine: invalid scope %q", scope)
	}
	if cfg.MinWorkingSeconds < 0 {
		return nil, errors.New("engine: min_working_seconds must not be negative")
	}
	if cfg.SubagentStuckTimeoutMinutes < 0 {
		return nil, errors.New("engine: subagent_stuck_timeout_minutes must not be negative")
	}
	if cfg.StuckCooldownSeconds < 0 {
		return nil, errors.New("engine: stuck_cooldown_seconds must not be negative")
	}
	if cfg.BlockedAuthConfirmationSeconds < 0 {
		return nil, errors.New("engine: blocked_auth_confirmation_seconds must not be negative")
	}

	notif := cfg.Notification
	if notif == (config.NotificationConfig{}) {
		notif = config.DefaultConfig().Notification
	} else {
		if notif.ActiveLevel == "" {
			notif.ActiveLevel = "active"
		}
		if notif.UrgentLevel == "" {
			notif.UrgentLevel = "timeSensitive"
		}
		if notif.GroupPrefix == "" {
			notif.GroupPrefix = "herdr-notice"
		}
		if notif.SummaryMaxLines <= 0 {
			notif.SummaryMaxLines = 3
		}
		if notif.SummaryMaxChars <= 0 {
			notif.SummaryMaxChars = 280
		}
	}
	if notif.SummaryMaxLines > 3 {
		return nil, errors.New("engine: notification.summary_max_lines must be at most 3")
	}
	activeLevel := bark.Level(notif.ActiveLevel)
	urgentLevel := bark.Level(notif.UrgentLevel)
	if !validBarkLevel(activeLevel) {
		return nil, fmt.Errorf("engine: invalid notification.active_level %q", notif.ActiveLevel)
	}
	if !validBarkLevel(urgentLevel) {
		return nil, fmt.Errorf("engine: invalid notification.urgent_level %q", notif.UrgentLevel)
	}

	hcBin, readLines, readTimeout := normalizedHCReadSettings(cfg)
	readMaxParallel := cfg.HC.ReadMaxParallel
	if readMaxParallel <= 0 {
		readMaxParallel = 4
	}

	localHost := strings.TrimSpace(cfg.MachineName)
	if localHost == "" {
		hostname := opts.Hostname
		if hostname == nil {
			hostname = os.Hostname
		}
		host, err := hostname()
		host = strings.TrimSpace(host)
		switch {
		case err != nil:
			logger.Warn("hostname lookup failed; using fallback device name", "error", err.Error())
			localHost = UnknownHost
		case host == "":
			logger.Warn("hostname is empty; using fallback device name")
			localHost = UnknownHost
		default:
			localHost = host
		}
	}
	localHost = strings.TrimSpace(localHost)
	if localHost == "" {
		localHost = UnknownHost
	}

	reader := opts.ScreenReader
	if reader == nil {
		reader = hcScreenReader{binary: hcBin, lines: readLines, timeout: readTimeout}
	}

	stream := opts.Stream
	if stream == nil {
		var err error
		stream, err = hc.NewEventStream(hc.StreamOptions{
			Binary:           hcBin,
			HeartbeatTimeout: time.Duration(cfg.HC.HeartbeatTimeoutSeconds) * time.Second,
			ReconnectInitial: time.Duration(cfg.HC.ReconnectInitialSeconds) * time.Second,
			ReconnectMax:     time.Duration(cfg.HC.ReconnectMaxSeconds) * time.Second,
			Logger:           logger,
			Now:              clock.Now,
		})
		if err != nil {
			return nil, fmt.Errorf("engine: create hc event stream: %w", err)
		}
	}

	checkInterval := opts.StuckCheckInterval
	if checkInterval <= 0 {
		checkInterval = 15 * time.Second
	}

	e := &Engine{
		cfg:                                 cfg,
		stream:                              stream,
		notifier:                            opts.Notifier,
		clock:                               clock,
		logger:                              logger,
		localHost:                           localHost,
		scope:                               scope,
		allowMachines:                       normalizeMachineSet(cfg.Machines.Allow),
		denyMachines:                        normalizeMachineSet(cfg.Machines.Deny),
		minWorking:                          time.Duration(cfg.MinWorkingSeconds) * time.Second,
		stuckTimeout:                        time.Duration(cfg.SubagentStuckTimeoutMinutes) * time.Minute,
		stuckCooldown:                       time.Duration(cfg.StuckCooldownSeconds) * time.Second,
		stuckCheckInterval:                  checkInterval,
		blockedAuthGrace:                    time.Duration(cfg.BlockedAuthConfirmationSeconds) * time.Second,
		screenReader:                        reader,
		fetchScreenSummary:                  opts.FetchScreenSummary,
		notifyOnIdle:                        opts.NotifyOnIdle,
		suppressMainDoneWithActiveSubagents: cfg.SuppressMainDoneWithActiveSubagents,
		readTimeout:                         readTimeout,
		readLines:                           readLines,
		readMaxParallel:                     readMaxParallel,
		activeLevel:                         activeLevel,
		urgentLevel:                         urgentLevel,
		sound:                               notif.Sound,
		groupPrefix:                         notif.GroupPrefix,
		summaryMaxLines:                     notif.SummaryMaxLines,
		summaryMaxChars:                     notif.SummaryMaxChars,
		icon:                                opts.Icon,
		terminals:                           make(map[string]*trackedTerminal),
	}

	if opts.FetchScreenSummary {
		capacity := readMaxParallel * 8
		if capacity < 16 {
			capacity = 16
		}
		e.summary = newSummaryPool(
			context.Background(),
			readMaxParallel,
			capacity,
			reader,
			opts.Notifier,
			logger,
			readTimeout,
			notif.SummaryMaxLines,
			notif.SummaryMaxChars,
		)
	}
	return e, nil
}

func validBarkLevel(level bark.Level) bool {
	switch level {
	case bark.LevelActive, bark.LevelTimeSensitive, bark.LevelPassive, bark.LevelCritical:
		return true
	default:
		return false
	}
}

// Run consumes the configured hc stream and evaluates subagent stuck fallback
// on an injected clock/ticker until ctx is canceled or the stream fails.
// Callers should invoke Close after Run returns to stop summary workers.
func (e *Engine) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if e.stream == nil {
		return errors.New("engine: stream is nil")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var ticker Ticker
	var tickerDone chan struct{}
	if e.stuckTimeout > 0 {
		ticker = e.clock.NewTicker(e.stuckCheckInterval)
		if ticker != nil {
			tickerDone = make(chan struct{})
			go func() {
				defer close(tickerDone)
				ch := ticker.Chan()
				for {
					select {
					case <-runCtx.Done():
						return
					case tickAt, ok := <-ch:
						if !ok {
							return
						}
						e.checkStuck(runCtx, tickAt)
					}
				}
			}()
		}
	}

	err := e.stream.Run(runCtx, func(msg hc.StreamMessage) error {
		return e.HandleMessage(runCtx, msg)
	})
	cancel()
	if ticker != nil {
		ticker.Stop()
	}
	if tickerDone != nil {
		<-tickerDone
	}
	return err
}

// HandleMessage processes one snapshot, event, heartbeat, missed, or unknown
// stream message. It is exported for deterministic replay tests.
func (e *Engine) HandleMessage(ctx context.Context, msg hc.StreamMessage) error {
	if ctx == nil {
		ctx = context.Background()
	}
	now := e.clock.Now()

	e.mu.Lock()
	var candidates []notificationCandidate
	var err error
	switch msg.Kind {
	case hc.MessageSnapshot, hc.MessageMissed:
		if msg.Snapshot == nil {
			err = fmt.Errorf("engine: %s message without snapshot", msg.Kind)
		} else {
			e.applySnapshotLocked(msg.Snapshot, now)
		}
	case hc.MessageEvent:
		if msg.Event == nil {
			err = errors.New("engine: event message without event")
		} else {
			candidates = e.handleEventLocked(msg.Event, now)
		}
	case hc.MessageHeartbeat, hc.MessageUnknown:
		// Heartbeats and future notification methods never refresh activity.
	default:
		// Unknown message kinds are ignored for forward compatibility.
	}
	e.mu.Unlock()

	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		e.dispatch(ctx, candidate)
	}
	return nil
}

// CheckStuck evaluates the silent-subagent fallback at the supplied time. It is
// useful for deterministic tests and manual clock advances.
func (e *Engine) CheckStuck(now time.Time) {
	e.checkStuck(context.Background(), now)
}

func (e *Engine) checkStuck(ctx context.Context, now time.Time) {
	if ctx == nil {
		ctx = context.Background()
	}
	probes := e.scheduleStuckProbes(now)
	if len(probes) == 0 {
		return
	}
	results := e.readStuckProbes(ctx, probes)

	e.mu.Lock()
	candidates := e.completeStuckProbesLocked(now, results)
	e.mu.Unlock()
	for _, candidate := range candidates {
		e.dispatch(ctx, candidate)
	}
}

type stuckScreenProbe struct {
	terminal *trackedTerminal
	key      string
	seq      uint64
}

type stuckScreenProbeResult struct {
	probe       stuckScreenProbe
	fingerprint string
	err         error
}

func (e *Engine) scheduleStuckProbes(now time.Time) []stuckScreenProbe {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.screenReader == nil {
		return nil
	}

	keys := make([]string, 0, len(e.terminals))
	for key := range e.terminals {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var probes []stuckScreenProbe
	for _, key := range keys {
		st := e.terminals[key]
		if !e.checkStuckLocked(st, now) || st.stuckProbeUnavailable || st.stuckProbeInFlight {
			continue
		}
		statusObs := statusFingerprint(st.currentStatus)
		if e.cooldownActive(st, statusObs+"|stuck", now) {
			e.logger.Debug("stuck reminder suppressed by cooldown",
				"terminal", st.key,
				"state", statusObs,
			)
			continue
		}
		if st.stuckProbeBaseline != "" &&
			now.Sub(st.stuckProbeBaselineAt) < e.stuckCheckInterval {
			continue
		}

		st.stuckProbeSeq++
		st.stuckProbeInFlight = true
		probes = append(probes, stuckScreenProbe{
			terminal: st,
			key:      st.key,
			seq:      st.stuckProbeSeq,
		})
	}
	return probes
}

func (e *Engine) readStuckProbes(ctx context.Context, probes []stuckScreenProbe) []stuckScreenProbeResult {
	results := make([]stuckScreenProbeResult, len(probes))
	workers := e.readMaxParallel
	if workers <= 0 {
		workers = 1
	}
	if workers > len(probes) {
		workers = len(probes)
	}

	jobs := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				results[index] = e.readStuckProbe(ctx, probes[index])
			}
		}()
	}
	for i := range probes {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

func (e *Engine) readStuckProbe(ctx context.Context, probe stuckScreenProbe) stuckScreenProbeResult {
	timeout := e.readTimeout
	if timeout <= 0 {
		timeout = hc.DefaultReadTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var screen string
	var err error
	if snapshotReader, ok := e.screenReader.(ScreenSnapshotReader); ok {
		screen, err = snapshotReader.ReadScreenSnapshot(readCtx, probe.key)
	} else {
		screen, err = e.screenReader.ReadScreenSummary(readCtx, probe.key)
	}
	if err == nil {
		screen = hc.NormalizeScreenSnapshot(screen)
	}
	return stuckScreenProbeResult{
		probe:       probe,
		fingerprint: screenFingerprint(screen),
		err:         err,
	}
}

func (e *Engine) completeStuckProbesLocked(
	now time.Time,
	results []stuckScreenProbeResult,
) []notificationCandidate {
	var candidates []notificationCandidate
	for _, result := range results {
		probe := result.probe
		st := probe.terminal
		if st == nil || e.terminals[probe.key] != st ||
			st.stuckProbeSeq != probe.seq || !st.stuckProbeInFlight {
			continue
		}
		st.stuckProbeInFlight = false
		if e.closed {
			st.invalidateStuckProbe()
			continue
		}
		if !e.checkStuckLocked(st, now) {
			st.invalidateStuckProbe()
			continue
		}
		if result.err != nil {
			st.invalidateStuckProbe()
			if hc.IsTerminalNotFound(result.err) {
				st.stuckProbeUnavailable = true
				e.logger.Info("stuck screen probe canceled; terminal unavailable",
					"terminal", st.key,
				)
			} else {
				e.logger.Warn("stuck screen probe failed; delaying stuck detection",
					"terminal", st.key,
					"error", result.err.Error(),
				)
			}
			continue
		}

		if st.stuckProbeBaseline == "" {
			st.stuckProbeBaseline = result.fingerprint
			st.stuckProbeBaselineAt = now
			e.logger.Debug("subagent screen baseline captured",
				"terminal", st.key,
			)
			continue
		}
		if result.fingerprint != st.stuckProbeBaseline {
			st.lastActivityAt = now
			st.clearStuckForActivity()
			st.stuckProbeBaseline = result.fingerprint
			st.stuckProbeBaselineAt = now
			e.logger.Debug("subagent screen changed; activity refreshed",
				"terminal", st.key,
			)
			continue
		}
		st.stuckProbeBaselineAt = now

		statusObs := statusFingerprint(st.currentStatus)
		stuckObs := statusObs + "|stuck"
		if e.cooldownActive(st, stuckObs, now) {
			continue
		}
		e.setCooldown(st, stuckObs, now)
		st.stuckActive = true
		st.stuckFingerprint = cooldownKey(st.role, stuckObs)
		st.stuckLastNotified = now

		candidates = append(candidates, e.buildCandidate(
			st,
			kindStuck,
			st.currentStatus,
			stuckFallback(e.stuckTimeout),
			fmt.Sprintf("%s:%d:%s:%s:%d",
				st.key,
				st.lifecycle,
				kindStuck,
				statusObs,
				now.UnixNano(),
			),
		))
	}
	return candidates
}

func screenFingerprint(screen string) string {
	sum := sha256.Sum256([]byte(screen))
	return fmt.Sprintf("%x", sum[:])
}

func (e *Engine) dispatch(ctx context.Context, candidate notificationCandidate) {
	if e.notifier == nil {
		return
	}
	if candidate.needSummary && e.fetchScreenSummary && e.summary != nil {
		if e.summary.submit(ctx, candidate) {
			logNotificationAudit(e.logger, candidate.notification, "summary_queued")
			return
		}
		e.logger.Warn("screen summary queue full; using fallback body",
			"terminal", candidate.terminalKey,
		)
	}
	if err := e.notifier.Enqueue(candidate.notification); err != nil {
		logNotificationAudit(e.logger, candidate.notification, "failed")
		e.logger.Warn("notification enqueue failed",
			"terminal", candidate.terminalKey,
			"level", candidate.notification.Level,
			"error", err.Error(),
		)
		return
	}
	logNotificationAudit(e.logger, candidate.notification, "enqueued")
}

// Snapshot returns a deep-copied, address-sorted view of tracked terminals.
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()

	keys := make([]string, 0, len(e.terminals))
	for key := range e.terminals {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	out := Snapshot{Terminals: make([]TerminalSnapshot, 0, len(keys))}
	for _, key := range keys {
		t := e.terminals[key]
		out.Terminals = append(out.Terminals, TerminalSnapshot{
			Address:             t.key,
			Machine:             t.machine,
			Remote:              t.remote,
			Parent:              t.parent,
			Labels:              cloneLabels(t.labels),
			Title:               t.title,
			Role:                t.role,
			Policy:              t.policy,
			CurrentStatus:       cloneStatus(t.currentStatus),
			LastStatus:          cloneStatus(t.lastStatus),
			WorkingSince:        cloneTime(t.workingSince),
			DelegatedStartedAt:  cloneTime(t.delegatedStartedAt),
			LastActivityAt:      t.lastActivityAt,
			Lifecycle:           t.lifecycle,
			Working:             t.cycleActive,
			Terminated:          t.terminated,
			AlreadyNotifiedDone: t.alreadyNotifiedDone,
			Stuck:               t.stuckActive,
		})
	}
	return out
}

// Close cancels pending confirmation timers and stops background summary
// workers. It is safe to call multiple times.
func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		for _, st := range e.terminals {
			e.cancelBlockedAuthLocked(st)
		}
		e.mu.Unlock()
		e.pendingAuthDispatchWG.Wait()
		if e.summary != nil {
			e.summary.close()
		}
	})
	return nil
}

func (e *Engine) applySnapshotLocked(snapshot *hc.Snapshot, now time.Time) {
	next := make(map[string]*trackedTerminal, len(snapshot.Terminals))
	snapshotStarts := make(map[string]time.Time, len(snapshot.Terminals))
	preservedAuth := make(map[*pendingBlockedAuthNotification]struct{})
	for i := range snapshot.Terminals {
		record := snapshot.Terminals[i]
		if record.Address == "" || !e.includeAddress(record.Address) {
			continue
		}
		st := e.newTerminalState(record, now)
		previous := e.terminals[record.Address]
		if previous != nil {
			if !previous.synthetic {
				st.lifecycle = previous.lifecycle
			}
			if previous.createdMS == record.CreatedMS && st.foregroundCwd == "" {
				st.foregroundCwd = previous.foregroundCwd
			}
			st.cooldowns = pruneCooldowns(previous.cooldowns, now)
			st.delegatedStartedAt = cloneTime(previous.delegatedStartedAt)
		}
		if record.Status != nil {
			st.currentStatus = cloneStatus(record.Status)
			st.lastStatus = cloneStatus(record.Status)
			st.knownAgent = true
			st.role = computeRole(st)
			if normalizeState(record.Status.State) == "working" {
				st.startCycle(now)
			}
		}
		st.observedState = statusFingerprint(st.currentStatus)
		if e.snapshotPreservesBlockedAuth(previous, st) {
			st.pendingBlockedAuth = previous.pendingBlockedAuth
			preservedAuth[st.pendingBlockedAuth] = struct{}{}
		}
		if st.terminated {
			st.clearDelegatedStart()
		}
		next[record.Address] = st
		snapshotStarts[record.Address] = snapshotTerminalStart(record, now)
	}
	for _, previous := range e.terminals {
		if previous.pendingBlockedAuth == nil {
			continue
		}
		if _, ok := preservedAuth[previous.pendingBlockedAuth]; !ok {
			e.cancelBlockedAuthLocked(previous)
		}
	}
	e.terminals = next
	if e.suppressMainDoneWithActiveSubagents {
		e.restoreDelegatedStartsLocked(snapshotStarts)
	}
}

func (e *Engine) snapshotPreservesBlockedAuth(previous, current *trackedTerminal) bool {
	if previous == nil || previous.pendingBlockedAuth == nil || current == nil {
		return false
	}
	if previous.createdMS != current.createdMS ||
		current.lifecycle != previous.pendingBlockedAuth.lifecycle ||
		current.terminated ||
		statusFingerprint(previous.currentStatus) != "blocked:auth" ||
		statusFingerprint(current.currentStatus) != "blocked:auth" ||
		!policyAllowsImmediate(current.role, current.policy) {
		return false
	}
	return true
}

func (e *Engine) restoreDelegatedStartsLocked(snapshotStarts map[string]time.Time) {
	for _, parent := range e.terminals {
		if parent.terminated || parent.role == RoleSubagent {
			continue
		}
		descendants := e.activeDescendantsLocked(parent.key)
		if len(descendants) == 0 {
			continue
		}
		earliest, ok := snapshotStarts[descendants[0].key]
		if !ok {
			continue
		}
		for _, descendant := range descendants[1:] {
			start, ok := snapshotStarts[descendant.key]
			if ok && start.Before(earliest) {
				earliest = start
			}
		}
		parent.retainDelegatedStartAt(earliest)
	}
}

func snapshotTerminalStart(record hc.Terminal, now time.Time) time.Time {
	if record.CreatedMS > 0 {
		return time.UnixMilli(int64(record.CreatedMS))
	}
	if record.StatusMS != nil && *record.StatusMS > 0 {
		return time.UnixMilli(int64(*record.StatusMS))
	}
	return now
}

func (e *Engine) handleEventLocked(event *hc.Event, now time.Time) []notificationCandidate {
	if st := e.terminals[event.Terminal]; st != nil {
		st.invalidateStuckProbe()
		st.stuckProbeUnavailable = false
	}
	switch event.Type {
	case hc.EventCreated, hc.EventRestarted:
		return e.handleCreatedLocked(event, now)
	case hc.EventStatus:
		return e.handleStatusLocked(event, now)
	case hc.EventTitle:
		e.handleTitleLocked(event, now)
	case hc.EventTurn:
		e.handleTurnLocked(event, now)
	case hc.EventLabels:
		e.handleLabelsLocked(event, now)
	case hc.EventFinished:
		return e.handleFinishedLocked(event, now)
	case hc.EventLost:
		return e.handleLostLocked(event, now)
	case hc.EventRemoved:
		e.handleRemovedLocked(event)
	case hc.EventForeground:
		e.handleForegroundLocked(event, now)
	case hc.EventKeep, hc.EventSize:
		e.touchLocked(event.Terminal, now)
	default:
		// Unknown future events keep the connection alive but do not mutate
		// terminal state or activity timers.
	}
	return nil
}

func (e *Engine) handleCreatedLocked(event *hc.Event, now time.Time) []notificationCandidate {
	record := event.Data.Terminal
	if record == nil {
		record = event.Data.Record
	}
	if record == nil || record.Address == "" || !e.includeAddress(record.Address) {
		return nil
	}

	lifecycle := uint64(1)
	previous := e.terminals[record.Address]
	if previous != nil {
		e.cancelBlockedAuthLocked(previous)
		if !previous.synthetic {
			lifecycle = previous.lifecycle + 1
		}
	}
	st := e.newTerminalState(*record, now)
	st.lifecycle = lifecycle
	e.terminals[record.Address] = st
	if st.terminated {
		return nil
	}
	if record.Status != nil {
		st.observedState = "none"
		return e.applyStatusLocked(st, record.Status, now)
	}
	st.observedState = "none"
	return nil
}

func (e *Engine) handleStatusLocked(event *hc.Event, now time.Time) []notificationCandidate {
	st := e.ensureTrackedLocked(event.Terminal, now)
	if st == nil {
		return nil
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()

	if event.Data.Reported != nil && *event.Data.Reported {
		st.knownAgent = true
	}
	if len(event.Data.Records) > 0 {
		st.knownAgent = true
	}
	// Any status event, including a clear, means the program has reported.
	st.knownAgent = true
	if st.terminated {
		return nil
	}

	if event.Data.Status == nil {
		e.cancelBlockedAuthLocked(st)
		oldRole := st.role
		oldObserved := st.observedState
		st.role = computeRole(st)
		if st.role != oldRole {
			st.cooldowns = make(map[string]time.Time)
		}
		st.currentStatus = nil
		st.observedState = "none"
		if oldObserved != "" && oldObserved != "none" && oldObserved != "working" {
			st.deleteCooldownForObserved(oldRole, oldObserved)
		}
		// Keep lastStatus, workingSince, cycleActive, and
		// alreadyNotifiedDone across the clear event.
		return nil
	}
	return e.applyStatusLocked(st, event.Data.Status, now)
}

func (e *Engine) applyStatusLocked(st *trackedTerminal, status *hc.Status, now time.Time) []notificationCandidate {
	if status == nil {
		return nil
	}
	newStatus := cloneStatus(status)
	oldObserved := st.observedState
	oldRole := st.role

	st.currentStatus = newStatus
	st.lastStatus = cloneStatus(newStatus)
	st.knownAgent = true
	newRole := computeRole(st)
	st.role = newRole
	if newRole != oldRole {
		st.cooldowns = make(map[string]time.Time)
	}
	newObserved := statusFingerprint(newStatus)
	if newObserved != "blocked:auth" || !policyAllowsImmediate(st.role, st.policy) {
		e.cancelBlockedAuthLocked(st)
	}
	if oldObserved != newObserved {
		st.deleteCooldownForObserved(oldRole, oldObserved)
	}
	st.observedState = newObserved

	state := normalizeState(newStatus.State)
	switch state {
	case "working":
		if !st.cycleActive {
			st.startCycle(now)
		}
		return nil

	case "done", "idle":
		hadActiveCycle := st.cycleActive
		st.endCycle(now)
		if oldObserved == newObserved {
			return nil
		}
		if !hadActiveCycle || !st.cycleEligible {
			return nil
		}
		if st.role != RoleMain || !policyAllowsCompletion(st.role, st.policy) || st.alreadyNotifiedDone {
			return nil
		}
		if state == "idle" && !e.notifyOnIdle {
			return nil
		}
		if e.suppressMainCompletion(st) {
			return nil
		}
		duration, ok := st.cycleDuration()
		if !ok || duration < e.minWorking {
			return nil
		}
		st.alreadyNotifiedDone = true
		kind := kindMainDone
		fallback := "工作已完成，详情请在 herdr 中查看。"
		if state == "idle" {
			kind = kindMainIdle
			fallback = "当前工作已结束并进入空闲状态。"
		}
		candidate := e.buildCandidate(
			st,
			kind,
			st.lastStatus,
			fallback,
			completionMessageID(st, kind),
		)
		st.clearDelegatedStart()
		return []notificationCandidate{candidate}

	case "blocked":
		st.endCycle(now)
		st.cycleEligible = false
		if oldObserved == newObserved {
			e.logger.Debug("duplicate blocked state ignored",
				"terminal", st.key,
				"state", newObserved,
			)
			return nil
		}
		if !policyAllowsImmediate(st.role, st.policy) {
			return nil
		}
		kind := blockedKind(newStatus)
		if kind == "auth" && e.blockedAuthGrace > 0 {
			e.scheduleBlockedAuthLocked(st)
			return nil
		}
		candidate, ok := e.blockedNotificationLocked(st, newStatus, newObserved, now)
		if !ok {
			return nil
		}
		return []notificationCandidate{candidate}

	case "error":
		st.endCycle(now)
		st.cycleEligible = false
		if oldObserved == newObserved {
			e.logger.Debug("duplicate error state ignored",
				"terminal", st.key,
			)
			return nil
		}
		if !policyAllowsImmediate(st.role, st.policy) {
			return nil
		}
		if e.cooldownActive(st, newObserved, now) {
			e.logger.Debug("error notification suppressed by cooldown",
				"terminal", st.key,
			)
			return nil
		}
		e.setCooldown(st, newObserved, now)
		return []notificationCandidate{e.buildCandidate(
			st,
			kindError,
			st.lastStatus,
			"Agent 报告了错误，详情请在 herdr 中查看。",
			statusMessageID(st, kindError, newObserved),
		)}

	default:
		st.endCycle(now)
		st.cycleEligible = false
		return nil
	}
}

func (e *Engine) scheduleBlockedAuthLocked(st *trackedTerminal) {
	if st == nil || e.blockedAuthGrace <= 0 || e.closed || st.pendingBlockedAuth != nil {
		return
	}
	pending := &pendingBlockedAuthNotification{lifecycle: st.lifecycle}
	st.pendingBlockedAuth = pending
	pending.timer = e.clock.AfterFunc(e.blockedAuthGrace, func() {
		e.confirmBlockedAuth(st.key, pending)
	})
}

func (e *Engine) confirmBlockedAuth(key string, pending *pendingBlockedAuthNotification) {
	now := e.clock.Now()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	st := e.terminals[key]
	if st == nil || st.pendingBlockedAuth != pending {
		e.mu.Unlock()
		return
	}
	st.pendingBlockedAuth = nil
	if st.lifecycle != pending.lifecycle ||
		st.terminated ||
		st.currentStatus == nil ||
		statusFingerprint(st.currentStatus) != "blocked:auth" ||
		!policyAllowsImmediate(st.role, st.policy) {
		e.mu.Unlock()
		return
	}

	candidate, ok := e.blockedNotificationLocked(st, st.currentStatus, "blocked:auth", now)
	if !ok {
		e.mu.Unlock()
		return
	}
	e.pendingAuthDispatchWG.Add(1)
	e.mu.Unlock()
	defer e.pendingAuthDispatchWG.Done()
	e.dispatch(context.Background(), candidate)
}

func (e *Engine) cancelBlockedAuthLocked(st *trackedTerminal) {
	if st == nil || st.pendingBlockedAuth == nil {
		return
	}
	if st.pendingBlockedAuth.timer != nil {
		st.pendingBlockedAuth.timer.Stop()
	}
	st.pendingBlockedAuth = nil
}

func (e *Engine) blockedNotificationLocked(
	st *trackedTerminal,
	status *hc.Status,
	observed string,
	now time.Time,
) (notificationCandidate, bool) {
	kind := blockedKind(status)
	if kind != "" && kind != "permission" && kind != "question" && kind != "auth" {
		e.logger.Warn("unknown blocked kind; treating as urgent",
			"terminal", st.key,
			"kind", kind,
		)
	}
	if e.cooldownActive(st, observed, now) {
		e.logger.Debug("blocked notification suppressed by cooldown",
			"terminal", st.key,
			"state", observed,
		)
		return notificationCandidate{}, false
	}
	e.setCooldown(st, observed, now)
	return e.buildCandidate(
		st,
		kindBlocked,
		status,
		"需要处理阻塞状态，详情请在 herdr 中查看。",
		statusMessageID(st, kindBlocked, observed),
	), true
}

func (e *Engine) handleTitleLocked(event *hc.Event, now time.Time) {
	st := e.ensureTrackedLocked(event.Terminal, now)
	if st == nil {
		return
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()
	st.title = event.Data.Title
}

func (e *Engine) handleTurnLocked(event *hc.Event, now time.Time) {
	st := e.ensureTrackedLocked(event.Terminal, now)
	if st == nil {
		return
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()
	if event.Data.Turn != nil {
		st.turn = *event.Data.Turn
	}
}

func (e *Engine) handleForegroundLocked(event *hc.Event, now time.Time) {
	st := e.ensureTrackedLocked(event.Terminal, now)
	if st == nil {
		return
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()
	st.applyForeground(event.Data.Foreground)
}

func (e *Engine) handleLabelsLocked(event *hc.Event, now time.Time) {
	st := e.ensureTrackedLocked(event.Terminal, now)
	if st == nil {
		return
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()

	oldRole := st.role
	oldPolicy := st.policy

	labels := event.Data.Labels
	if labels == nil && event.Data.Record != nil {
		labels = event.Data.Record.Labels
	}
	if labels != nil {
		st.labels = cloneLabels(labels)
	}
	if record := event.Data.Record; record != nil {
		st.applyForeground(record.Foreground)
		if record.State != "" {
			// A full hc Terminal record carries every metadata field, including
			// explicit empty values. Apply them as a replacement.
			st.parent = normalizeParent(record.Parent)
			st.title = record.Title
			st.cwd = record.Cwd
			st.name = stringValue(record.Name)
			st.reported = record.Reported
			st.turn = record.Turn
		} else {
			// Be tolerant of partial records in tests/forward-compatible
			// emitters: only apply fields that were actually supplied.
			if record.Parent != nil {
				st.parent = normalizeParent(record.Parent)
			}
			if record.Title != "" {
				st.title = record.Title
			}
			if record.Cwd != "" {
				st.cwd = record.Cwd
			}
			if record.Name != nil {
				st.name = stringValue(record.Name)
			}
			if record.Turn != 0 {
				st.turn = record.Turn
			}
		}
		if record.Reported || len(record.Records) > 0 || record.Status != nil {
			st.knownAgent = true
		}
	}
	if isAgentLabel(st.labels) {
		st.knownAgent = true
	}
	st.role = computeRole(st)
	st.policy = e.parsePolicy(st.labels, st.key)

	if st.role != oldRole || st.policy != oldPolicy {
		if !policyAllowsImmediate(st.role, st.policy) {
			e.cancelBlockedAuthLocked(st)
		}
		st.observedState = statusFingerprint(st.currentStatus)
		st.cooldowns = make(map[string]time.Time)
		st.stuckActive = false
		st.stuckFingerprint = ""
		st.stuckLastNotified = time.Time{}
	}
}

func (e *Engine) handleFinishedLocked(event *hc.Event, now time.Time) []notificationCandidate {
	st := e.ensureTrackedLocked(event.Terminal, now)
	if st == nil {
		return nil
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()
	e.cancelBlockedAuthLocked(st)
	if st.terminated {
		return nil
	}

	st.endCycle(now)
	eligibleCycle := st.cycleEligible
	st.cycleEligible = false
	st.terminated = true
	st.currentStatus = nil
	st.observedState = "terminated"
	st.cooldowns = make(map[string]time.Time)
	defer st.clearDelegatedStart()

	reason := stringValue(event.Data.Reason)
	killed, abnormal, normal := classifyExit(reason, event.Data.ExitCode, event.Data.Signal)
	if killed {
		return nil
	}
	if abnormal {
		if !policyAllowsUrgentExit(st.role, st.policy) {
			return nil
		}
		return []notificationCandidate{e.buildCandidate(
			st,
			kindAbnormalExit,
			st.lastStatus,
			exitFallback(reason, event.Data.ExitCode),
			lifecycleMessageID(st, kindAbnormalExit),
		)}
	}
	if !normal {
		return nil
	}

	switch st.role {
	case RoleMain:
		if !eligibleCycle || st.alreadyNotifiedDone || !policyAllowsCompletion(st.role, st.policy) {
			return nil
		}
		if st.lastStatus != nil {
			state := normalizeState(st.lastStatus.State)
			if state == "blocked" || state == "error" {
				return nil
			}
		}
		if e.suppressMainCompletion(st) {
			return nil
		}
		duration, ok := st.cycleDuration()
		if !ok || duration < e.minWorking {
			return nil
		}
		st.alreadyNotifiedDone = true
		return []notificationCandidate{e.buildCandidate(
			st,
			kindMainDone,
			st.lastStatus,
			"工作已完成，详情请在 herdr 中查看。",
			completionMessageID(st, kindMainDone),
		)}

	case RoleShell:
		if st.policy != PolicyAll {
			return nil
		}
		return []notificationCandidate{e.buildCandidate(
			st,
			kindShellDone,
			st.lastStatus,
			"终端已正常退出。",
			lifecycleMessageID(st, kindShellDone),
		)}
	}
	return nil
}

func (e *Engine) handleLostLocked(event *hc.Event, now time.Time) []notificationCandidate {
	st := e.ensureTrackedLocked(event.Terminal, now)
	if st == nil {
		return nil
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()
	e.cancelBlockedAuthLocked(st)
	if st.terminated {
		return nil
	}

	st.endCycle(now)
	st.cycleEligible = false
	st.terminated = true
	st.currentStatus = nil
	st.observedState = "terminated"
	st.cooldowns = make(map[string]time.Time)
	st.clearDelegatedStart()
	if strings.EqualFold(strings.TrimSpace(stringValue(event.Data.Reason)), "killed") {
		return nil
	}
	if !policyAllowsUrgentExit(st.role, st.policy) {
		return nil
	}
	return []notificationCandidate{e.buildCandidate(
		st,
		kindLost,
		st.lastStatus,
		"终端连接已丢失，详情请在 herdr 中查看。",
		lifecycleMessageID(st, kindLost),
	)}
}

func (e *Engine) handleRemovedLocked(event *hc.Event) {
	if event.Terminal == "" {
		return
	}
	if st := e.terminals[event.Terminal]; st != nil {
		e.cancelBlockedAuthLocked(st)
	}
	delete(e.terminals, event.Terminal)
}

func (e *Engine) touchLocked(key string, now time.Time) {
	st := e.ensureTrackedLocked(key, now)
	if st == nil {
		return
	}
	st.lastActivityAt = now
	st.clearStuckForActivity()
}

func (e *Engine) checkStuckLocked(st *trackedTerminal, now time.Time) bool {
	if e.stuckTimeout <= 0 || st == nil || st.terminated || st.role != RoleSubagent {
		return false
	}
	if !policyAllowsStuck(st.role, st.policy) {
		return false
	}
	if st.currentStatus == nil || normalizeState(st.currentStatus.State) != "working" {
		return false
	}
	return now.Sub(st.lastActivityAt) >= e.stuckTimeout
}

func (e *Engine) ensureTrackedLocked(key string, now time.Time) *trackedTerminal {
	if key == "" || !e.includeAddress(key) {
		return nil
	}
	if st := e.terminals[key]; st != nil {
		return st
	}
	machine, remote := e.machineFor(key)
	st := &trackedTerminal{
		key:            key,
		machine:        machine,
		remote:         remote,
		lastActivityAt: now,
		lifecycle:      1,
		synthetic:      true,
		observedState:  "none",
		role:           RoleShell,
		policy:         PolicyDefault,
		cooldowns:      make(map[string]time.Time),
	}
	e.terminals[key] = st
	return st
}

type terminalIdentity struct {
	machine string
	address string
}

func (e *Engine) suppressMainCompletion(st *trackedTerminal) bool {
	if !e.suppressMainDoneWithActiveSubagents || !e.hasActiveSubagentsLocked(st.key) {
		return false
	}
	st.retainDelegatedStart()
	return true
}

func (e *Engine) hasActiveSubagents(parentAddr string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hasActiveSubagentsLocked(parentAddr)
}

func (e *Engine) hasActiveSubagentsLocked(parentAddr string) bool {
	return len(e.activeDescendantsLocked(parentAddr)) > 0
}

func (e *Engine) activeDescendantsLocked(parentAddr string) []*trackedTerminal {
	target := e.addressIdentity(parentAddr)
	var descendants []*trackedTerminal
	for key, terminal := range e.terminals {
		if e.addressIdentity(key) == target {
			continue
		}
		if !e.isDescendantOf(terminal, target) {
			continue
		}
		if !terminalIsStopped(terminal) {
			descendants = append(descendants, terminal)
		}
	}
	return descendants
}

func (e *Engine) isDescendantOf(terminal *trackedTerminal, target terminalIdentity) bool {
	visited := make(map[terminalIdentity]struct{})
	for current := terminal; current != nil; {
		currentID := e.addressIdentity(current.key)
		if _, seen := visited[currentID]; seen {
			return false
		}
		visited[currentID] = struct{}{}
		if current.parent == "" {
			return false
		}
		parentID := e.parentIdentity(current)
		if parentID == target {
			return true
		}
		current = e.findTerminalByIdentity(parentID)
	}
	return false
}

func (e *Engine) addressIdentity(address string) terminalIdentity {
	address = strings.TrimSpace(address)
	machine, _ := e.machineFor(address)
	base := address
	if slash := strings.Index(address, "/"); slash >= 0 {
		base = address[slash+1:]
	}
	return terminalIdentity{
		machine: normalizeMachine(machine),
		address: strings.TrimSpace(base),
	}
}

func (e *Engine) parentIdentity(terminal *trackedTerminal) terminalIdentity {
	parent := strings.TrimSpace(terminal.parent)
	if strings.Contains(parent, "/") {
		return e.addressIdentity(parent)
	}
	machine := normalizeMachine(terminal.machine)
	if machine == "" {
		machine = normalizeMachine(e.localHost)
	}
	return terminalIdentity{machine: machine, address: parent}
}

func (e *Engine) findTerminalByIdentity(identity terminalIdentity) *trackedTerminal {
	for key, terminal := range e.terminals {
		if e.addressIdentity(key) == identity {
			return terminal
		}
	}
	return nil
}

func terminalIsStopped(terminal *trackedTerminal) bool {
	if terminal.terminated {
		return true
	}
	if terminal.currentStatus == nil {
		return false
	}
	switch normalizeState(terminal.currentStatus.State) {
	case "done", "idle":
		return true
	default:
		return false
	}
}

func (e *Engine) newTerminalState(record hc.Terminal, now time.Time) *trackedTerminal {
	machine, remote := e.machineFor(record.Address)
	labels := cloneLabels(record.Labels)
	st := &trackedTerminal{
		key:            record.Address,
		machine:        machine,
		remote:         remote,
		parent:         normalizeParent(record.Parent),
		labels:         labels,
		title:          record.Title,
		cwd:            record.Cwd,
		foregroundCwd:  foregroundCwd(record.Foreground),
		name:           stringValue(record.Name),
		turn:           record.Turn,
		createdMS:      record.CreatedMS,
		reported:       record.Reported,
		knownAgent:     record.Reported || len(record.Records) > 0 || record.Status != nil || isAgentLabel(labels),
		lastActivityAt: now,
		lifecycle:      1,
		terminated:     record.State != "" && !record.IsLive(),
		observedState:  "none",
		cooldowns:      make(map[string]time.Time),
	}
	st.role = computeRole(st)
	st.policy = e.parsePolicy(st.labels, st.key)
	return st
}

func (st *trackedTerminal) applyForeground(foreground *hc.Foreground) {
	if cwd := foregroundCwd(foreground); cwd != "" {
		st.foregroundCwd = cwd
	}
}

func foregroundCwd(foreground *hc.Foreground) string {
	if foreground == nil {
		return ""
	}
	return strings.TrimSpace(foreground.Cwd)
}

func (e *Engine) includeAddress(address string) bool {
	if address == "" {
		return false
	}
	machine, remote := e.machineFor(address)
	if e.scope == config.ScopeLocal {
		return !remote
	}
	normalized := normalizeMachine(machine)
	if _, denied := e.denyMachines[normalized]; denied {
		return false
	}
	if len(e.allowMachines) > 0 {
		if _, allowed := e.allowMachines[normalized]; !allowed {
			return false
		}
	}
	return true
}

func (e *Engine) machineFor(address string) (machine string, remote bool) {
	if slash := strings.Index(address, "/"); slash >= 0 {
		prefix := strings.TrimSpace(address[:slash])
		if prefix == "" {
			prefix = UnknownHost
		}
		return prefix, true
	}
	if strings.TrimSpace(e.localHost) == "" {
		return UnknownHost, false
	}
	return e.localHost, false
}

func normalizeMachineSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = normalizeMachine(value)
		if value != "" {
			out[value] = struct{}{}
		}
	}
	return out
}

func normalizeMachine(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func computeRole(st *trackedTerminal) Role {
	if isTruthyLabel(st.labels[LabelSubagent]) || st.parent != "" {
		return RoleSubagent
	}
	if st.knownAgent || st.currentStatus != nil {
		return RoleMain
	}
	return RoleShell
}

func isAgentLabel(labels map[string]string) bool {
	return isTruthyLabel(labels[LabelAgent])
}

func isTruthyLabel(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), "true")
}

func (e *Engine) parsePolicy(labels map[string]string, terminal string) NoticePolicy {
	raw, ok := labels[LabelNotice]
	if !ok || strings.TrimSpace(raw) == "" {
		return PolicyDefault
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(PolicyMute):
		return PolicyMute
	case string(PolicyStuckOnly):
		return PolicyStuckOnly
	case string(PolicyAll):
		return PolicyAll
	default:
		e.logger.Warn("invalid herdr.notice label; using default policy",
			"terminal", terminal,
			"value", raw,
		)
		return PolicyDefault
	}
}

func policyAllowsImmediate(role Role, policy NoticePolicy) bool {
	if policy == PolicyMute || policy == PolicyStuckOnly {
		return false
	}
	return role == RoleMain || role == RoleSubagent
}

func policyAllowsUrgentExit(role Role, policy NoticePolicy) bool {
	if policy == PolicyMute || policy == PolicyStuckOnly {
		return false
	}
	if role == RoleShell {
		return policy == PolicyAll
	}
	return role == RoleMain || role == RoleSubagent
}

func policyAllowsCompletion(role Role, policy NoticePolicy) bool {
	return role == RoleMain && (policy == PolicyDefault || policy == PolicyAll)
}

func policyAllowsStuck(role Role, policy NoticePolicy) bool {
	return role == RoleSubagent && policy != PolicyMute
}

func classifyExit(reason string, exitCode *int, signal *int) (killed, abnormal, normal bool) {
	reason = strings.ToLower(strings.TrimSpace(reason))
	if reason == "killed" {
		return true, false, false
	}
	if exitCode != nil {
		if *exitCode != 0 {
			return false, true, false
		}
		return false, false, true
	}
	switch {
	case signal != nil,
		reason == "signaled",
		reason == "holder_lost",
		reason == "server_stop",
		reason == "host_shutdown",
		reason == "stopped_by_restart":
		return false, true, false
	default:
		return false, false, true
	}
}

func statusFingerprint(status *hc.Status) string {
	if status == nil {
		return "none"
	}
	state := normalizeState(status.State)
	if state == "" {
		return "unknown"
	}
	if state == "blocked" {
		kind := blockedKind(status)
		if kind == "" {
			kind = "unknown"
		}
		return "blocked:" + kind
	}
	return state
}

func normalizeState(state string) string {
	return strings.ToLower(strings.TrimSpace(state))
}

func (st *trackedTerminal) startCycle(now time.Time) {
	start := now
	st.workingSince = &start
	st.cycleActive = true
	st.cycleEligible = true
	st.cycleEndedAt = time.Time{}
	st.alreadyNotifiedDone = false
}

func (st *trackedTerminal) endCycle(now time.Time) {
	if !st.cycleActive {
		return
	}
	st.cycleActive = false
	st.cycleEndedAt = now
}

func (st *trackedTerminal) retainDelegatedStart() {
	if st.workingSince == nil {
		return
	}
	st.retainDelegatedStartAt(*st.workingSince)
}

func (st *trackedTerminal) retainDelegatedStartAt(start time.Time) {
	if st.delegatedStartedAt == nil || start.Before(*st.delegatedStartedAt) {
		st.delegatedStartedAt = cloneTime(&start)
	}
}

func (st *trackedTerminal) clearDelegatedStart() {
	st.delegatedStartedAt = nil
}

func (st *trackedTerminal) completionStart() *time.Time {
	if st.delegatedStartedAt == nil {
		return st.workingSince
	}
	if st.workingSince == nil || st.delegatedStartedAt.Before(*st.workingSince) {
		return st.delegatedStartedAt
	}
	return st.workingSince
}

func (st *trackedTerminal) cycleDuration() (time.Duration, bool) {
	start := st.completionStart()
	if start == nil {
		return 0, false
	}
	if st.cycleEndedAt.IsZero() {
		return 0, false
	}
	return st.cycleEndedAt.Sub(*start), true
}

func cooldownKey(role Role, observed string) string {
	return string(role) + "|" + observed
}

func (e *Engine) cooldownActive(st *trackedTerminal, observed string, now time.Time) bool {
	if e.stuckCooldown <= 0 {
		return false
	}
	until, ok := st.cooldowns[cooldownKey(st.role, observed)]
	return ok && now.Before(until)
}

func (e *Engine) setCooldown(st *trackedTerminal, observed string, now time.Time) {
	if e.stuckCooldown <= 0 {
		return
	}
	if st.cooldowns == nil {
		st.cooldowns = make(map[string]time.Time)
	}
	st.cooldowns[cooldownKey(st.role, observed)] = now.Add(e.stuckCooldown)
}

func (st *trackedTerminal) deleteCooldownForObserved(role Role, observed string) {
	if st.cooldowns == nil || observed == "" || observed == "none" {
		return
	}
	delete(st.cooldowns, cooldownKey(role, observed))
	delete(st.cooldowns, cooldownKey(role, observed+"|stuck"))
}

func (st *trackedTerminal) clearStuckForActivity() {
	st.invalidateStuckProbe()
	st.stuckProbeUnavailable = false
	if st.cooldowns != nil {
		if st.stuckFingerprint != "" {
			delete(st.cooldowns, st.stuckFingerprint)
		}
		delete(st.cooldowns, cooldownKey(st.role, statusFingerprint(st.currentStatus)+"|stuck"))
	}
	st.stuckActive = false
	st.stuckFingerprint = ""
	st.stuckLastNotified = time.Time{}
}

func (st *trackedTerminal) invalidateStuckProbe() {
	st.stuckProbeSeq++
	st.stuckProbeInFlight = false
	st.stuckProbeBaseline = ""
	st.stuckProbeBaselineAt = time.Time{}
}

func pruneCooldowns(cooldowns map[string]time.Time, now time.Time) map[string]time.Time {
	out := make(map[string]time.Time)
	for key, until := range cooldowns {
		if until.After(now) {
			out[key] = until
		}
	}
	return out
}

func completionMessageID(st *trackedTerminal, kind notificationKind) string {
	var start int64
	if completionStart := st.completionStart(); completionStart != nil {
		start = completionStart.UnixNano()
	}
	return fmt.Sprintf("%s:%d:%s:%d", st.key, st.lifecycle, kind, start)
}

func statusMessageID(st *trackedTerminal, kind notificationKind, observed string) string {
	return fmt.Sprintf("%s:%d:%s:%s", st.key, st.lifecycle, kind, observed)
}

func lifecycleMessageID(st *trackedTerminal, kind notificationKind) string {
	return fmt.Sprintf("%s:%d:%s", st.key, st.lifecycle, kind)
}

func cloneStatus(status *hc.Status) *hc.Status {
	if status == nil {
		return nil
	}
	out := *status
	if status.Kind != nil {
		value := *status.Kind
		out.Kind = &value
	}
	if status.Progress != nil {
		value := *status.Progress
		out.Progress = &value
	}
	return &out
}

func cloneLabels(labels map[string]string) map[string]string {
	if labels == nil {
		return nil
	}
	out := make(map[string]string, len(labels))
	for key, value := range labels {
		out[key] = value
	}
	return out
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func normalizeParent(parent *string) string {
	if parent == nil {
		return ""
	}
	return strings.TrimSpace(*parent)
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
