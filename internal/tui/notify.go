package tui

import (
	"os"
	"strings"
	"unicode"
)

// FormatTerminalNotification formats an OSC 9 terminal notification sequence.
// It returns an empty string when NO_COLOR is set or TERM is "dumb".
func FormatTerminalNotification(title, body string) string {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return ""
	}
	title = sanitizeNotificationText(title)
	body = sanitizeNotificationText(body)
	var msg string
	switch {
	case title != "" && body != "":
		msg = title + ": " + body
	case title != "":
		msg = title
	default:
		msg = body
	}
	if msg == "" {
		return ""
	}
	return "\x1b]9;" + msg + "\x07"
}

func sanitizeNotificationText(s string) string {
	s = strings.TrimSpace(s)
	return strings.Map(func(r rune) rune {
		if r == '\x1b' || r == '\x07' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
