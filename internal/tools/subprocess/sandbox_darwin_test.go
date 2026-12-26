package subprocess

import (
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/policy"
)

func assertBalancedSExpr(t *testing.T, s string) {
	t.Helper()
	depth := 0
	inString := false
	escaped := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				t.Fatalf("unexpected closing paren at byte %d in profile:\n%s", i, s)
			}
		}
	}
	if inString {
		t.Fatalf("unterminated string literal in profile:\n%s", s)
	}
	if depth != 0 {
		t.Fatalf("unbalanced parentheses (depth=%d) in profile:\n%s", depth, s)
	}
}

func TestBuildDarwinSeatbeltProfile_ReadOnlyNetworkDisabled(t *testing.T) {
	profile, err := BuildDarwinSeatbeltProfile("/Users/dev/project", policy.Policy{
		Sandbox: "read-only",
		Network: "disabled",
	})
	if err != nil {
		t.Fatalf("BuildDarwinSeatbeltProfile() error = %v", err)
	}
	assertBalancedSExpr(t, profile)

	for _, want := range []string{
		"(version 1)",
		"(deny default)",
		"(allow process-exec)",
		"(allow process-fork)",
		"(allow sysctl-read)",
		"(allow mach-lookup)",
		`(subpath "/usr/lib")`,
		`(subpath "/System/Library")`,
		`(subpath "/Library/Frameworks")`,
		`(subpath "/usr/share")`,
		`(subpath "/private/var/db/dyld")`,
		`(subpath "/bin")`,
		`(subpath "/usr/bin")`,
		`(subpath "/opt/homebrew")`,
		`(subpath "/usr/local")`,
		`(literal "/dev/null")`,
		`(literal "/dev/urandom")`,
		`(literal "/dev/random")`,
		`(literal "/dev/zero")`,
		`(literal "/dev/tty")`,
		`(subpath "/Users/dev/project")`,
		"(deny network*)",
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("expected profile to contain %q\nprofile:\n%s", want, profile)
		}
	}

	for _, forbid := range []string{
		`(subpath "/private/tmp")`,
		`(subpath "/private/var/folders")`,
		"(allow network-outbound)",
		"(allow network-inbound (local ip))",
		"(allow file-write*)",
	} {
		if strings.Contains(profile, forbid) {
			t.Errorf("expected read-only/offline profile NOT to contain %q\nprofile:\n%s", forbid, profile)
		}
	}

	// Ensure workspace path only appears once (in file-read*, never in file-write*).
	if count := strings.Count(profile, `(subpath "/Users/dev/project")`); count != 1 {
		t.Errorf("expected workspace subpath exactly once in read-only profile, got %d\nprofile:\n%s", count, profile)
	}
}

func TestBuildDarwinSeatbeltProfile_WorkspaceWriteNetworkEnabled(t *testing.T) {
	profile, err := BuildDarwinSeatbeltProfile("/Users/dev/project", policy.Policy{
		Sandbox: "workspace-write",
		Network: "enabled",
	})
	if err != nil {
		t.Fatalf("BuildDarwinSeatbeltProfile() error = %v", err)
	}
	assertBalancedSExpr(t, profile)

	for _, want := range []string{
		`(subpath "/Users/dev/project")`,
		`(subpath "/private/tmp")`,
		`(subpath "/private/var/folders")`,
		"(allow network-outbound)",
		"(allow network-inbound (local ip))",
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("expected profile to contain %q\nprofile:\n%s", want, profile)
		}
	}

	if strings.Contains(profile, "(deny network*)") {
		t.Errorf("expected network-enabled profile NOT to contain (deny network*)\nprofile:\n%s", profile)
	}

	// Workspace appears in both file-read* and file-write*.
	if count := strings.Count(profile, `(subpath "/Users/dev/project")`); count != 2 {
		t.Errorf("expected workspace subpath twice in workspace-write profile, got %d\nprofile:\n%s", count, profile)
	}
	// Temp directories appear in both file-read* and file-write* so bash heredocs/readbacks work.
	for _, tmpDir := range []string{`(subpath "/private/tmp")`, `(subpath "/private/var/folders")`} {
		if count := strings.Count(profile, tmpDir); count != 2 {
			t.Errorf("expected %s twice (read+write) in workspace-write profile, got %d\nprofile:\n%s", tmpDir, count, profile)
		}
	}
}

func TestBuildDarwinSeatbeltProfile_FullAccessNetworkDisabled(t *testing.T) {
	profile, err := BuildDarwinSeatbeltProfile("/Users/dev/project", policy.Policy{
		Sandbox: "full-access",
		Network: "disabled",
	})
	if err != nil {
		t.Fatalf("BuildDarwinSeatbeltProfile() error = %v", err)
	}
	assertBalancedSExpr(t, profile)

	for _, want := range []string{
		"(allow file-read*)",
		"(allow file-write*)",
		"(deny network*)",
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("expected profile to contain %q\nprofile:\n%s", want, profile)
		}
	}
}

func TestBuildDarwinSeatbeltProfile_Escaping(t *testing.T) {
	ws := `/Users/dev/my "quoted" \path (allow default)`
	profile, err := BuildDarwinSeatbeltProfile(ws, policy.Policy{
		Sandbox: "workspace-write",
		Network: "disabled",
	})
	if err != nil {
		t.Fatalf("BuildDarwinSeatbeltProfile() error = %v", err)
	}
	assertBalancedSExpr(t, profile)

	want := `(subpath "/Users/dev/my \"quoted\" \\path (allow default)")`
	if !strings.Contains(profile, want) {
		t.Errorf("expected escaped workspace rule %q\nprofile:\n%s", want, profile)
	}
}

func TestBuildDarwinSeatbeltProfile_RejectsInvalidInputs(t *testing.T) {
	cases := []struct {
		name      string
		workspace string
		policy    policy.Policy
	}{
		{name: "empty workspace", workspace: "", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "relative workspace", workspace: "relative/path", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "uncleaned dotdot", workspace: "/Users/dev/../etc", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "trailing slash", workspace: "/Users/dev/project/", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "null byte", workspace: "/Users/dev/proj\x00ect", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "newline", workspace: "/Users/dev/proj\nect", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "carriage return", workspace: "/Users/dev/proj\rect", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "tab", workspace: "/Users/dev/proj\tect", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "del char", workspace: "/Users/dev/proj\x7fect", policy: policy.Policy{Sandbox: "read-only"}},
		{name: "invalid policy sandbox", workspace: "/Users/dev/project", policy: policy.Policy{Sandbox: "bogus"}},
		{name: "invalid policy network", workspace: "/Users/dev/project", policy: policy.Policy{Sandbox: "read-only", Network: "maybe"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildDarwinSeatbeltProfile(tc.workspace, tc.policy); err == nil {
				t.Errorf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
