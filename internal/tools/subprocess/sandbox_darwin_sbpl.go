package subprocess

import (
	"fmt"
	"path"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

// BuildDarwinSeatbeltProfile generates a macOS Seatbelt (SBPL) profile enforcing
// the requested filesystem and network policy for workspace.
func BuildDarwinSeatbeltProfile(workspace string, p policy.Policy) (string, error) {
	p = p.Defaults()
	if err := p.Validate(); err != nil {
		return "", err
	}
	if err := validateSeatbeltWorkspace(workspace); err != nil {
		return "", err
	}

	ws := escapeSBPLString(workspace)
	var b strings.Builder

	b.WriteString("(version 1)\n")
	b.WriteString("(deny default)\n")
	b.WriteString("(allow process-exec)\n")
	b.WriteString("(allow process-fork)\n")
	b.WriteString("(allow sysctl-read)\n")
	b.WriteString("(allow mach-lookup)\n")

	// Minimal baseline reads needed for dyld, system libraries, device nodes,
	// standard binaries, and the target workspace.
	b.WriteString("(allow file-read*\n")
	for _, dir := range []string{
		"/usr/lib",
		"/System/Library",
		"/Library/Frameworks",
		"/usr/share",
		"/private/var/db/dyld",
		"/bin",
		"/usr/bin",
		"/opt/homebrew",
		"/usr/local",
	} {
		fmt.Fprintf(&b, "  (subpath %s)\n", escapeSBPLString(dir))
	}
	for _, dev := range []string{
		"/dev/null",
		"/dev/urandom",
		"/dev/random",
		"/dev/zero",
		"/dev/tty",
	} {
		fmt.Fprintf(&b, "  (literal %s)\n", escapeSBPLString(dev))
	}
	fmt.Fprintf(&b, "  (subpath %s)\n", ws)
	b.WriteString(")\n")

	// Always permit writing to /dev/null and /dev/tty for standard shell I/O.
	b.WriteString("(allow file-write*\n")
	b.WriteString("  (literal \"/dev/null\")\n")
	b.WriteString("  (literal \"/dev/tty\")\n")
	b.WriteString(")\n")

	switch p.Sandbox {
	case "read-only":
		// No workspace or temp directory writes permitted.
	case "workspace-write":
		b.WriteString("(allow file-read*\n")
		b.WriteString("  (subpath \"/private/tmp\")\n")
		b.WriteString("  (subpath \"/private/var/folders\")\n")
		b.WriteString(")\n")
		b.WriteString("(allow file-write*\n")
		fmt.Fprintf(&b, "  (subpath %s)\n", ws)
		b.WriteString("  (subpath \"/private/tmp\")\n")
		b.WriteString("  (subpath \"/private/var/folders\")\n")
		b.WriteString(")\n")
	case "full-access":
		b.WriteString("(allow file-read*)\n")
		b.WriteString("(allow file-write*)\n")
	}

	if p.Network == "disabled" {
		b.WriteString("(deny network*)\n")
	} else {
		b.WriteString("(allow network-outbound)\n")
		b.WriteString("(allow network-inbound (local ip))\n")
	}

	return b.String(), nil
}

func validateSeatbeltWorkspace(workspace string) error {
	if workspace == "" {
		return fmt.Errorf("sandbox workspace is required")
	}
	for _, r := range workspace {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("sandbox workspace contains invalid control character")
		}
	}
	if !strings.HasPrefix(workspace, "/") {
		return fmt.Errorf("sandbox workspace must be an absolute path")
	}
	if path.Clean(workspace) != workspace {
		return fmt.Errorf("sandbox workspace must be a clean path")
	}
	return nil
}

// escapeSBPLString encodes s as a Scheme string literal, escaping backslashes
// and double quotes to prevent SBPL injection.
func escapeSBPLString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '"':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	b.WriteByte('"')
	return b.String()
}
