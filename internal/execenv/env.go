// Package execenv limits ambient environment inheritance by tool processes.
package execenv

import (
	"os"
	"runtime"
	"strings"
)

// Filter returns a fresh, non-nil environment. Only nil selects the current
// process environment. An empty result must not trigger os/exec inheritance.
func Filter(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	out := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || strings.ContainsRune(entry, 0) {
			continue
		}
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		switch key {
		case "PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TZ",
			"TMPDIR", "TMP", "TEMP", "SYSTEMROOT", "WINDIR", "PATHEXT", "USERPROFILE", "USERNAME":
			out = append(out, entry)
		}
	}
	return out
}
