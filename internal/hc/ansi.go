package hc

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// StripANSI removes ANSI/VT escape sequences and control characters while
// preserving newlines and tabs. It is safe for UTF-8 text.
func StripANSI(input string) string {
	var stripped strings.Builder
	stripped.Grow(len(input))
	for i := 0; i < len(input); {
		r, size := utf8.DecodeRuneInString(input[i:])
		if r == utf8.RuneError && size == 1 {
			switch input[i] {
			case 0x9b:
				i = skipCSI(input, i+1)
			case 0x9d:
				i = skipStringSequence(input, i+1, true)
			case 0x90, 0x98, 0x9e, 0x9f:
				i = skipStringSequence(input, i+1, false)
			default:
				i++
			}
			continue
		}
		switch r {
		case 0x1b:
			i = skipEscape(input, i)
		case 0x9b:
			i = skipCSI(input, i+size)
		case 0x9d:
			i = skipStringSequence(input, i+size, true)
		case 0x90, 0x98, 0x9e, 0x9f:
			i = skipStringSequence(input, i+size, false)
		default:
			if r == '\n' || r == '\t' || !unicode.IsControl(r) {
				stripped.WriteRune(r)
			}
			i += size
		}
	}
	return stripped.String()
}

func skipEscape(s string, i int) int {
	i++ // ESC
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		return skipCSI(s, i+1)
	case ']':
		return skipStringSequence(s, i+1, true)
	case 'P', 'X', '^', '_':
		return skipStringSequence(s, i+1, false)
	}
	if s[i] >= 0x20 && s[i] <= 0x2f {
		i++
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
			i++
		}
		return i
	}
	if s[i] >= 0x30 && s[i] <= 0x7e {
		return i + 1
	}
	return i
}

func skipCSI(s string, i int) int {
	for i < len(s) {
		c := s[i]
		if c >= 0x40 && c <= 0x7e {
			return i + 1
		}
		if c >= 0x20 && c <= 0x3f {
			i++
			continue
		}
		return i
	}
	return i
}

func skipStringSequence(s string, i int, allowBEL bool) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == 0x9c || (r == utf8.RuneError && size == 1 && s[i] == 0x9c) {
			return i + size
		}
		if r == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
			return i + 2
		}
		if allowBEL && r == 0x07 {
			return i + size
		}
		i += size
	}
	return i
}
