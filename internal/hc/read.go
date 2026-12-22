package hc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	DefaultReadLines       = 15
	DefaultReadTimeout     = 2 * time.Second
	DefaultSummaryMaxLines = 3
	DefaultSummaryMaxChars = 280
)

// ErrTerminalNotFound marks a terminal that hc no longer has available,
// including terminals that have already exited and been reclaimed.
var ErrTerminalNotFound = errors.New("hc terminal not found")

type ReadOptions struct {
	Timeout        time.Duration
	MaxLines       int
	MaxChars       int
	CommandContext func(ctx context.Context, name string, args ...string) *exec.Cmd
}

// ReadScreenSummary runs `hc read <addr> --lines N` with a default 2 second
// timeout, strips terminal escapes, and returns the last few useful lines.
func ReadScreenSummary(ctx context.Context, hcBin, addr string, lines int) (string, error) {
	return ReadScreenSummaryWithOptions(ctx, hcBin, addr, lines, ReadOptions{})
}

func ReadScreenSummaryWithOptions(ctx context.Context, hcBin, addr string, lines int, opts ReadOptions) (string, error) {
	maxLines := opts.MaxLines
	if maxLines <= 0 {
		maxLines = DefaultSummaryMaxLines
	}
	maxChars := opts.MaxChars
	if maxChars <= 0 {
		maxChars = DefaultSummaryMaxChars
	}
	raw, err := readScreenRaw(ctx, hcBin, addr, lines, opts.Timeout, opts.CommandContext)
	if err != nil {
		return "", err
	}
	return SummarizeScreen(StripANSI(raw), maxLines, maxChars), nil
}

// ReadScreenSnapshot runs `hc read <addr> --lines N` and returns the complete
// readable screen with ANSI escapes removed and line endings/trailing
// whitespace normalized. Unlike ReadScreenSummary, it does not apply the
// notification body's line or character limits.
func ReadScreenSnapshot(ctx context.Context, hcBin, addr string, lines int) (string, error) {
	return ReadScreenSnapshotWithOptions(ctx, hcBin, addr, lines, ReadOptions{})
}

func ReadScreenSnapshotWithOptions(ctx context.Context, hcBin, addr string, lines int, opts ReadOptions) (string, error) {
	raw, err := readScreenRaw(ctx, hcBin, addr, lines, opts.Timeout, opts.CommandContext)
	if err != nil {
		return "", err
	}
	return NormalizeScreenSnapshot(raw), nil
}

func readScreenRaw(
	ctx context.Context,
	hcBin, addr string,
	lines int,
	timeout time.Duration,
	commandContext func(ctx context.Context, name string, args ...string) *exec.Cmd,
) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	binary, resolveErr := ResolveBinary(hcBin)
	if resolveErr != nil {
		return "", fmt.Errorf("hc read %q: %w", addr, resolveErr)
	}
	if lines <= 0 {
		lines = DefaultReadLines
	}
	if timeout <= 0 {
		timeout = DefaultReadTimeout
	}
	if commandContext == nil {
		commandContext = exec.CommandContext
	}

	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := commandContext(readCtx, binary, "read", addr, "--lines", strconv.Itoa(lines))
	cmd.WaitDelay = 250 * time.Millisecond
	stdout := &tailBuffer{limit: 1 << 20}
	stderr := &tailBuffer{limit: 64 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		if readCtx.Err() != nil {
			return "", fmt.Errorf("hc read %q: %w", addr, readCtx.Err())
		}
		detail := sanitizeErrorText(stderr.String())
		if isTerminalNotFoundDetail(detail) {
			if detail != "" {
				return "", fmt.Errorf("hc read %q: %w: %s", addr, ErrTerminalNotFound, detail)
			}
			return "", fmt.Errorf("hc read %q: %w", addr, ErrTerminalNotFound)
		}
		if detail != "" {
			return "", fmt.Errorf("hc read %q: %w: %s", addr, err, detail)
		}
		return "", fmt.Errorf("hc read %q: %w", addr, err)
	}

	return stdout.String(), nil
}

// IsTerminalNotFound reports whether an hc read error means the terminal is no
// longer present (not found, exited, or otherwise unavailable).
func IsTerminalNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrTerminalNotFound) {
		return true
	}
	return isTerminalNotFoundDetail(err.Error())
}

func isTerminalNotFoundDetail(detail string) bool {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return false
	}
	var payload struct {
		Error struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(detail), &payload) == nil {
		switch strings.ToLower(strings.TrimSpace(payload.Error.Kind)) {
		case "not_found", "exited", "gone":
			return true
		}
		message := strings.ToLower(payload.Error.Message)
		if strings.Contains(message, "no terminal") ||
			strings.Contains(message, "terminal not found") ||
			strings.Contains(message, "terminal has exited") ||
			strings.Contains(message, "terminal exited") {
			return true
		}
	}
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "not_found") ||
		strings.Contains(lower, "no terminal") ||
		strings.Contains(lower, "terminal not found") ||
		strings.Contains(lower, "terminal has exited") ||
		strings.Contains(lower, "terminal exited")
}

// SummarizeScreen normalizes a terminal screen capture into at most maxLines
// non-empty lines and truncates by Unicode rune to maxChars.
func SummarizeScreen(text string, maxLines, maxChars int) string {
	if maxLines <= 0 {
		maxLines = DefaultSummaryMaxLines
	}
	if maxLines > 3 {
		maxLines = 3
	}
	if maxChars <= 0 {
		maxChars = DefaultSummaryMaxChars
	}

	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	rawLines := strings.Split(text, "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		line = collapseWhitespace(line)
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}

	for len(lines) > 1 && isPromptLine(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 1 && isPromptLine(lines[0]) {
		return ""
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}

	summary := strings.Join(lines, "\n")
	runes := []rune(summary)
	if len(runes) <= maxChars {
		return summary
	}
	if maxChars == 1 {
		return "…"
	}
	return "…" + string(runes[len(runes)-(maxChars-1):])
}

// NormalizeScreenSnapshot strips ANSI/control escapes and normalizes line
// endings and trailing whitespace per line. It preserves all screen lines,
// leading indentation, and interior spacing, without notification limits.
func NormalizeScreenSnapshot(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = StripANSI(text)
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRightFunc(line, unicode.IsSpace)
	}
	return strings.Join(lines, "\n")
}

func collapseWhitespace(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace {
				out.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		out.WriteRune(r)
		inSpace = false
	}
	return strings.TrimSpace(out.String())
}

func isPromptLine(line string) bool {
	s := strings.TrimSpace(line)
	if s == "" {
		return false
	}
	switch s {
	case "$", "#", "%", ">", "❯", "➜":
		return true
	}
	if strings.ContainsAny(s, "❯➜") && len([]rune(s)) <= 3 {
		return true
	}
	if strings.Contains(s, "@") && strings.Contains(s, ":") {
		last := s[len(s)-1]
		if last == '#' || last == '$' || last == '%' {
			return true
		}
	}
	return false
}

func sanitizeErrorText(s string) string {
	s = StripANSI(s)
	s = collapseWhitespace(s)
	runes := []rune(s)
	if len(runes) > 240 {
		s = string(runes[:240]) + "…"
	}
	return s
}

type tailBuffer struct {
	buf   []byte
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	if len(p) >= b.limit {
		b.buf = append(b.buf[:0], p[len(p)-b.limit:]...)
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.limit {
		drop := len(b.buf) + len(p) - b.limit
		b.buf = append(b.buf[:0], b.buf[drop:]...)
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailBuffer) String() string {
	return string(b.buf)
}
