package hc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os/exec"
	"sync"
	"time"
)

var (
	ErrLineTooLong = errors.New("hc events: line exceeds maximum size")
	errMissed      = errors.New("hc events: subscriber missed events")
)

type StreamMessageKind string

const (
	MessageSnapshot  StreamMessageKind = "snapshot"
	MessageEvent     StreamMessageKind = "event"
	MessageMissed    StreamMessageKind = "missed"
	MessageHeartbeat StreamMessageKind = "heartbeat"
	MessageUnknown   StreamMessageKind = "unknown"
)

type StreamMessage struct {
	Kind         StreamMessageKind
	Snapshot     *Snapshot
	Event        *Event
	HeartbeatSeq uint64
	RawMethod    string
	ReceivedAt   time.Time
}

type StreamOptions struct {
	Binary           string        // default "hc"
	HeartbeatTimeout time.Duration // default 45s
	ReconnectInitial time.Duration // default 1s
	ReconnectMax     time.Duration // default 30s
	NoBackoff        bool          // disables reconnect delay (maps reconnect_initial_seconds = 0)
	StableAfter      time.Duration // default 30s
	MaxLineBytes     int           // default 8 MiB
	StderrLimit      int           // default 64 KiB
	Jitter           float64       // default 0.2 when neither Jitter nor NoJitter is set
	NoJitter         bool
	Rand             *rand.Rand
	Logger           *slog.Logger
	Now              func() time.Time
	Sleep            func(ctx context.Context, d time.Duration) error
	CommandContext   func(ctx context.Context, name string, args ...string) *exec.Cmd
}

type EventStream struct {
	opts StreamOptions
}

func NewEventStream(opts StreamOptions) (*EventStream, error) {
	normalized, err := normalizeStreamOptions(opts)
	if err != nil {
		return nil, err
	}
	return &EventStream{opts: normalized}, nil
}

func normalizeStreamOptions(opts StreamOptions) (StreamOptions, error) {
	if opts.Binary == "" {
		opts.Binary = "hc"
	}
	if opts.HeartbeatTimeout < 0 {
		return StreamOptions{}, errors.New("hc: heartbeat timeout must not be negative")
	}
	if opts.HeartbeatTimeout == 0 {
		opts.HeartbeatTimeout = 45 * time.Second
	}
	if opts.ReconnectInitial < 0 {
		return StreamOptions{}, errors.New("hc: reconnect initial delay must not be negative")
	}
	if opts.ReconnectMax < 0 {
		return StreamOptions{}, errors.New("hc: reconnect max delay must not be negative")
	}
	if opts.NoBackoff {
		opts.ReconnectInitial = 0
		opts.ReconnectMax = 0
	} else {
		if opts.ReconnectInitial == 0 {
			opts.ReconnectInitial = time.Second
		}
		if opts.ReconnectMax == 0 {
			opts.ReconnectMax = 30 * time.Second
		}
		if opts.ReconnectMax < opts.ReconnectInitial {
			return StreamOptions{}, errors.New("hc: reconnect max delay must be >= initial delay")
		}
	}
	if opts.StableAfter < 0 {
		return StreamOptions{}, errors.New("hc: stable-after duration must not be negative")
	}
	if opts.StableAfter == 0 {
		opts.StableAfter = 30 * time.Second
	}
	if opts.MaxLineBytes < 0 {
		return StreamOptions{}, errors.New("hc: max line bytes must not be negative")
	}
	if opts.MaxLineBytes == 0 {
		opts.MaxLineBytes = 8 << 20
	}
	if opts.StderrLimit <= 0 {
		opts.StderrLimit = 64 << 10
	}
	if opts.Jitter < 0 || opts.Jitter > 1 {
		return StreamOptions{}, errors.New("hc: jitter must be between 0 and 1")
	}
	if opts.NoJitter {
		opts.Jitter = 0
	} else if opts.Jitter == 0 {
		opts.Jitter = 0.2
	}
	if opts.Rand == nil {
		opts.Rand = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepContext
	}
	if opts.CommandContext == nil {
		opts.CommandContext = exec.CommandContext
	}
	return opts, nil
}

// Run connects to `hc events --json`, emits snapshots/events/heartbeats, and
// automatically reconnects with capped exponential backoff until ctx is done.
func (s *EventStream) Run(ctx context.Context, emit func(StreamMessage) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if emit == nil {
		return errors.New("hc: stream emit callback must not be nil")
	}

	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		started := s.opts.Now()
		snapshotSeen, err := s.runOnce(ctx, emit)
		if ctx.Err() != nil {
			return ctx.Err()
		}

		var fatal fatalStreamError
		if errors.As(err, &fatal) {
			return fatal.err
		}
		var emitErr emitError
		if errors.As(err, &emitErr) {
			return emitErr.err
		}

		if err != nil && !errors.Is(err, errMissed) {
			s.opts.Logger.Warn("hc event stream disconnected",
				"attempt", attempt+1,
				"error", sanitizeForLog(err.Error()),
			)
		} else if errors.Is(err, errMissed) {
			s.opts.Logger.Debug("hc event stream resynchronizing after missed events")
		}

		if snapshotSeen && s.opts.Now().Sub(started) >= s.opts.StableAfter {
			attempt = 0
		}
		delay := s.backoff(attempt)
		attempt++
		s.opts.Logger.Debug("hc event stream reconnecting",
			"attempt", attempt,
			"delay", delay,
		)
		if err := s.opts.Sleep(ctx, delay); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
}

func (s *EventStream) runOnce(ctx context.Context, emit func(StreamMessage) error) (bool, error) {
	binary, resolveErr := ResolveBinary(s.opts.Binary)
	if resolveErr != nil {
		return false, fatalStreamError{err: fmt.Errorf("hc events: %w", resolveErr)}
	}

	cmdCtx, cancelCmd := context.WithCancel(ctx)
	cmd := s.opts.CommandContext(cmdCtx, binary, "events", "--json")
	cmd.WaitDelay = 250 * time.Millisecond

	// `hc events` treats stdin EOF as a request to stop; keep the pipe open
	// until we deliberately tear the child down.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancelCmd()
		return false, fmt.Errorf("hc events: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancelCmd()
		_ = stdin.Close()
		return false, fmt.Errorf("hc events: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancelCmd()
		_ = stdin.Close()
		_ = stdout.Close()
		return false, fmt.Errorf("hc events: stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		cancelCmd()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return false, fatalStreamError{err: fmt.Errorf("hc events: start %q: %w", binary, err)}
	}

	var stderrBuf tailBuffer
	stderrBuf.limit = s.opts.StderrLimit
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(&stderrBuf, stderr)
	}()

	type lineResult struct {
		line []byte
		err  error
	}
	lineCh := make(chan lineResult, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		reader := bufio.NewReaderSize(stdout, 64*1024)
		for {
			line, err := readLineLimited(reader, s.opts.MaxLineBytes)
			if len(line) > 0 || err == nil {
				select {
				case lineCh <- lineResult{line: line}:
				case <-cmdCtx.Done():
					return
				}
			}
			if err != nil {
				select {
				case lineCh <- lineResult{err: err}:
				case <-cmdCtx.Done():
				}
				return
			}
		}
	}()

	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			cancelCmd()
			_ = stdin.Close()
			_ = stdout.Close()
			_ = stderr.Close()
			<-stderrDone
			<-readerDone
			_ = cmd.Wait()
			if stderrBuf.buf != nil && len(stderrBuf.buf) > 0 {
				s.opts.Logger.Debug("hc events stderr", "text", sanitizeForLog(stderrBuf.String()))
			}
		})
	}
	defer cleanup()

	timer := time.NewTimer(s.opts.HeartbeatTimeout)
	defer timer.Stop()
	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(s.opts.HeartbeatTimeout)
	}

	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
			return false, errors.New("hc events: no output before heartbeat timeout")
		case result, ok := <-lineCh:
			if !ok {
				return false, errors.New("hc events: stream closed before snapshot")
			}
			if result.err != nil {
				if errors.Is(result.err, io.EOF) {
					return false, errors.New("hc events: stream closed before snapshot")
				}
				return false, result.err
			}
			line := bytes.TrimSpace(result.line)
			if len(line) == 0 {
				continue
			}
			snapshot, err := decodeSnapshot(line)
			if err != nil {
				return false, fmt.Errorf("hc events: first line is not a snapshot: %w", err)
			}
			resetTimer()
			msg := StreamMessage{
				Kind:       MessageSnapshot,
				Snapshot:   snapshot,
				ReceivedAt: s.opts.Now(),
			}
			if err := emit(msg); err != nil {
				return true, emitError{err: err}
			}
			goto connected
		}
	}

connected:
	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-timer.C:
			return true, errors.New("hc events: heartbeat timeout")
		case result, ok := <-lineCh:
			if !ok {
				return true, errors.New("hc events: stream closed")
			}
			if result.err != nil {
				if errors.Is(result.err, io.EOF) {
					return true, errors.New("hc events: stream closed")
				}
				return true, result.err
			}
			line := bytes.TrimSpace(result.line)
			if len(line) == 0 {
				continue
			}
			resetTimer()
			msg, err := decodeNotificationLine(line)
			if err != nil {
				return true, fmt.Errorf("hc events: %w", err)
			}
			msg.ReceivedAt = s.opts.Now()
			switch msg.Kind {
			case MessageHeartbeat, MessageEvent:
				if err := emit(msg); err != nil {
					return true, emitError{err: err}
				}
			case MessageMissed:
				if err := emit(msg); err != nil {
					return true, emitError{err: err}
				}
				return true, errMissed
			case MessageUnknown:
				// Unknown future notifications keep the connection alive.
			}
		}
	}
}

func (s *EventStream) backoff(attempt int) time.Duration {
	if s.opts.ReconnectInitial <= 0 || s.opts.ReconnectMax <= 0 {
		return 0
	}
	delay := s.opts.ReconnectInitial
	for i := 0; i < attempt; i++ {
		if delay >= s.opts.ReconnectMax/2 {
			delay = s.opts.ReconnectMax
			break
		}
		delay *= 2
	}
	if delay > s.opts.ReconnectMax {
		delay = s.opts.ReconnectMax
	}
	if s.opts.Jitter > 0 && delay > 0 {
		f := s.opts.Rand.Float64()
		factor := 1 - s.opts.Jitter + 2*s.opts.Jitter*f
		delay = time.Duration(float64(delay) * factor)
		if delay > s.opts.ReconnectMax {
			delay = s.opts.ReconnectMax
		}
	}
	return delay
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func decodeSnapshot(line []byte) (*Snapshot, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(line, &object); err != nil {
		return nil, errors.New("invalid JSON")
	}
	if hasKey(object, "method") || hasKey(object, "jsonrpc") {
		return nil, errors.New("expected snapshot, got JSON-RPC")
	}
	if !hasKey(object, "seq") {
		return nil, errors.New("snapshot missing seq")
	}
	if !hasKey(object, "terminals") {
		return nil, errors.New("snapshot missing terminals")
	}
	if bytes.Equal(bytes.TrimSpace(object["terminals"]), []byte("null")) {
		return nil, errors.New("snapshot terminals must be an array")
	}
	var snapshot Snapshot
	if err := json.Unmarshal(line, &snapshot); err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	if snapshot.Terminals == nil {
		snapshot.Terminals = []Terminal{}
	}
	for i := range snapshot.Terminals {
		if snapshot.Terminals[i].Address == "" {
			return nil, fmt.Errorf("snapshot terminal[%d] missing address", i)
		}
		if snapshot.Terminals[i].State == "" {
			return nil, fmt.Errorf("snapshot terminal[%d] missing state", i)
		}
	}
	return &snapshot, nil
}

func decodeNotificationLine(line []byte) (StreamMessage, error) {
	var envelope struct {
		JSONRPC string          `json:"jsonrpc"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(line, &envelope); err != nil {
		return StreamMessage{}, fmt.Errorf("invalid JSON-RPC: %w", err)
	}
	if envelope.JSONRPC != "2.0" {
		return StreamMessage{}, errors.New("unsupported JSON-RPC version")
	}
	if envelope.Method == "" {
		return StreamMessage{}, errors.New("JSON-RPC method missing")
	}

	switch envelope.Method {
	case "event":
		if len(envelope.Params) == 0 {
			return StreamMessage{}, errors.New("event params missing")
		}
		var event Event
		if err := json.Unmarshal(envelope.Params, &event); err != nil {
			return StreamMessage{}, fmt.Errorf("decode event: %w", err)
		}
		return StreamMessage{Kind: MessageEvent, Event: &event}, nil
	case "heartbeat":
		if len(envelope.Params) == 0 {
			return StreamMessage{}, errors.New("heartbeat params missing")
		}
		var params struct {
			Seq *uint64 `json:"seq"`
		}
		if err := json.Unmarshal(envelope.Params, &params); err != nil {
			return StreamMessage{}, fmt.Errorf("decode heartbeat: %w", err)
		}
		if params.Seq == nil {
			return StreamMessage{}, errors.New("heartbeat seq missing")
		}
		return StreamMessage{Kind: MessageHeartbeat, HeartbeatSeq: *params.Seq}, nil
	case "missed":
		if len(envelope.Params) == 0 {
			return StreamMessage{}, errors.New("missed params missing")
		}
		snapshot, err := decodeSnapshot(envelope.Params)
		if err != nil {
			return StreamMessage{}, fmt.Errorf("decode missed snapshot: %w", err)
		}
		return StreamMessage{Kind: MessageMissed, Snapshot: snapshot}, nil
	default:
		return StreamMessage{Kind: MessageUnknown, RawMethod: envelope.Method}, nil
	}
}

func readLineLimited(reader *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > max {
			return nil, ErrLineTooLong
		}
		line = append(line, fragment...)
		if err == nil {
			return bytes.TrimRight(line, "\r\n"), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			line = bytes.TrimRight(line, "\r\n")
			if len(line) == 0 {
				return nil, io.EOF
			}
			return line, nil
		}
		return nil, err
	}
}

func sanitizeForLog(s string) string {
	s = StripANSI(s)
	s = collapseWhitespace(s)
	runes := []rune(s)
	if len(runes) > 300 {
		s = string(runes[:300]) + "…"
	}
	return s
}

type emitError struct {
	err error
}

func (e emitError) Error() string { return e.err.Error() }
func (e emitError) Unwrap() error { return e.err }

type fatalStreamError struct {
	err error
}

func (e fatalStreamError) Error() string { return e.err.Error() }
func (e fatalStreamError) Unwrap() error { return e.err }
