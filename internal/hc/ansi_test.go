package hc

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStripANSI(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "csi colors", input: "\x1b[31mred\x1b[0m", want: "red"},
		{name: "csi private mode", input: "\x1b[?25lhidden\x1b[?25h", want: "hidden"},
		{name: "osc title bel", input: "\x1b]0;window title\x07visible", want: "visible"},
		{name: "osc hyperlink st", input: "\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\", want: "link"},
		{name: "dcs", input: "\x1bPq#0;2;0;0;0\x1b\\after", want: "after"},
		{name: "charset designation", input: "\x1b(Bhello", want: "hello"},
		{name: "eight bit csi", input: "\x9b31mred\x9b0m", want: "red"},
		{name: "controls", input: "a\r\nb\tc\x00\x07\x7f", want: "a\nb\tc"},
		{name: "invalid utf8", input: "a\xffb", want: "ab"},
		{name: "unicode", input: "✅ 完成 · devbox", want: "✅ 完成 · devbox"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := StripANSI(tt.input); got != tt.want {
				t.Fatalf("StripANSI(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSummarizeScreen(t *testing.T) {
	got := SummarizeScreen("  first   line  \n\nsecond\tline\nthird line\nfourth line\n", 3, 280)
	if got != "second line\nthird line\nfourth line" {
		t.Fatalf("SummarizeScreen() = %q", got)
	}
	if got := SummarizeScreen("$ \n", 3, 280); got != "" {
		t.Fatalf("prompt-only summary = %q, want empty", got)
	}
	if got := SummarizeScreen("❯", 3, 280); got != "" {
		t.Fatalf("prompt-only summary = %q, want empty", got)
	}
	got = SummarizeScreen("build failed\nerror: permission denied\nuser@host:~/repo$ ", 3, 280)
	if got != "build failed\nerror: permission denied" {
		t.Fatalf("trailing prompt summary = %q", got)
	}
	if got := SummarizeScreen("one\ntwo\nthree\nfour", 2, 280); got != "three\nfour" {
		t.Fatalf("maxLines=2 summary = %q", got)
	}

	long := strings.Repeat("界", 400)
	got = SummarizeScreen(long, 3, 280)
	if utf8.RuneCountInString(got) != 280 {
		t.Fatalf("rune count = %d, want 280", utf8.RuneCountInString(got))
	}
	if !strings.HasPrefix(got, "…") || !utf8.ValidString(got) {
		t.Fatalf("invalid truncation: prefix=%q valid=%v", got[:min(3, len(got))], utf8.ValidString(got))
	}
	if got[len(got)-3:] != "界" {
		t.Fatalf("tail was not preserved: %q", got[len(got)-3:])
	}
}
