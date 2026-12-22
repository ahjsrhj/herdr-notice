package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/herdr/herdr-notice/internal/hc"
)

func TestNotificationBodyDeduplicationUsesFinalSubtitle(t *testing.T) {
	engine := mustNewEngine(t, testConfig(), Options{
		ScreenReader: &testScreenReader{},
		Clock:        newFakeClock(testBaseTime),
	})
	baseTerminal := func() *trackedTerminal {
		return &trackedTerminal{
			key:            "t1",
			machine:        "devbox",
			role:           RoleMain,
			lastActivityAt: testBaseTime,
		}
	}

	fallback := "工作已完成，详情请在 herdr 中查看。"
	longTitle := strings.Repeat("long-title-", 7)
	multilineTitle := "First line of title\nSecond line of title"
	longProject := strings.Repeat("p", 32)
	longKey := strings.Repeat("k", 48)
	truncatedTitle := strings.Repeat("x", 40)

	tests := []struct {
		name          string
		kind          notificationKind
		terminal      func() *trackedTerminal
		status        *hc.Status
		fallback      string
		wantBody      string
		checkSubtitle func(t *testing.T, subtitle string)
	}{
		{
			name:     "short title is deduplicated",
			kind:     kindMainDone,
			terminal: baseTerminal,
			status:   statusWith("done", "", "Build complete", ""),
			fallback: fallback,
			wantBody: fallback,
			checkSubtitle: func(t *testing.T, subtitle string) {
				if !strings.Contains(subtitle, "Build complete") {
					t.Fatalf("subtitle = %q, want short title", subtitle)
				}
			},
		},
		{
			name:     "stuck short title uses timeout explanation",
			kind:     kindStuck,
			terminal: baseTerminal,
			status:   statusWith("working", "", "Figma Design Research And Analysis", ""),
			fallback: stuckFallback(time.Minute),
			wantBody: stuckFallback(time.Minute),
		},
		{
			name:     "title over 60 runes is preserved",
			kind:     kindError,
			terminal: baseTerminal,
			status:   statusWith("error", "", longTitle, ""),
			fallback: "Agent 报告了错误，详情请在 herdr 中查看。",
			wantBody: longTitle,
			checkSubtitle: func(t *testing.T, subtitle string) {
				if strings.Contains(subtitle, longTitle) {
					t.Fatalf("subtitle = %q, unexpectedly contains full long title", subtitle)
				}
				if !strings.HasSuffix(subtitle, "…") {
					t.Fatalf("subtitle = %q, want truncated title suffix", subtitle)
				}
			},
		},
		{
			name:     "multi-line title is preserved",
			kind:     kindMainDone,
			terminal: baseTerminal,
			status:   statusWith("done", "", multilineTitle, ""),
			fallback: fallback,
			wantBody: multilineTitle,
			checkSubtitle: func(t *testing.T, subtitle string) {
				if strings.Contains(subtitle, "\n") {
					t.Fatalf("subtitle = %q, want single-line subtitle", subtitle)
				}
			},
		},
		{
			name: "subtitle truncated at 120 runes preserves title body",
			kind: kindMainDone,
			terminal: func() *trackedTerminal {
				terminal := baseTerminal()
				terminal.key = longKey
				terminal.foregroundCwd = "/work/" + longProject
				return terminal
			},
			status:   statusWith("done", "", truncatedTitle, ""),
			fallback: fallback,
			wantBody: truncatedTitle,
			checkSubtitle: func(t *testing.T, subtitle string) {
				if got := len([]rune(subtitle)); got != subtitleMaxRunes {
					t.Fatalf("subtitle rune length = %d, want %d", got, subtitleMaxRunes)
				}
				if !strings.HasSuffix(subtitle, "…") {
					t.Fatalf("subtitle = %q, want truncation suffix", subtitle)
				}
				if strings.Contains(subtitle, truncatedTitle) {
					t.Fatalf("subtitle = %q, unexpectedly contains full title", subtitle)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := engine.buildCandidate(
				test.terminal(),
				test.kind,
				test.status,
				test.fallback,
				"dedup-test",
			)
			n := candidate.notification
			if n.Body != test.wantBody {
				t.Fatalf("body = %q, want %q", n.Body, test.wantBody)
			}
			if test.checkSubtitle != nil {
				test.checkSubtitle(t, n.Subtitle)
			}
		})
	}
}
