package notifytext

import (
	"strings"

	"github.com/herdr/herdr-notice/internal/hc"
)

const UnknownHost = "unknown-host"

// SanitizeShort strips ANSI and control sequences, collapses whitespace, and
// truncates text to at most maxRunes Unicode runes.
func SanitizeShort(text string, maxRunes int) string {
	text = hc.StripANSI(text)
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	return TruncateRunes(text, maxRunes)
}

// SanitizeSummary sanitizes and bounds multi-line summary text using the same
// line and rune limits as engine notification bodies.
func SanitizeSummary(text string, maxLines, maxChars int) string {
	if maxLines <= 0 {
		maxLines = 3
	}
	if maxLines > 3 {
		maxLines = 3
	}
	if maxChars <= 0 {
		maxChars = 280
	}
	return hc.SummarizeScreen(hc.StripANSI(text), maxLines, maxChars)
}

// TruncateRunes truncates text to at most maxRunes Unicode runes, appending an
// ellipsis when content is dropped.
func TruncateRunes(text string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

// FitTitle joins a sanitized prefix and device suffix within maxRunes while
// always retaining the device name.
func FitTitle(prefix, device string, maxRunes int) string {
	device = SanitizeShort(device, 80)
	if device == "" {
		device = UnknownHost
	}
	suffix := " · " + device
	prefix = SanitizeShort(prefix, 80)
	if prefix == "" {
		return device
	}
	if maxRunes <= 0 {
		return prefix + suffix
	}
	maxPrefix := maxRunes - len([]rune(suffix))
	if maxPrefix < 1 {
		return device
	}
	prefixRunes := []rune(prefix)
	if len(prefixRunes) > maxPrefix {
		if maxPrefix == 1 {
			prefix = "…"
		} else {
			prefix = string(prefixRunes[:maxPrefix-1]) + "…"
		}
	}
	return prefix + suffix
}
