package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func TestParseRule(t *testing.T) {
	tests := []struct {
		rule     string
		wantTool string
		wantSpec string
		wantHas  bool
		wantOK   bool
	}{
		{"Glob", "glob", "", false, true},
		{"  glob  ", "glob", "", false, true},
		{"Bash(go test *)", "bash", "go test *", true, true},
		{"Read(.env)", "read_file", ".env", true, true},
		{"Read(secrets/**)", "read_file", "secrets/**", true, true},
		{"WebFetch(domain:pkg.go.dev)", "web_fetch", "domain:pkg.go.dev", true, true},
		{"Grep(TODO)", "search_files", "TODO", true, true},
		{"Write(src/*.go)", "write_file", "src/*.go", true, true},
		{"Edit(cmd/main.go)", "edit_file", "cmd/main.go", true, true},
		{"TodoWrite", "todo_write", "", false, true},
		{"CustomTool(arg1)", "customtool", "arg1", true, true},
		{"", "", "", false, false},
		{"Bash()", "", "", false, false},
		{"Bash(unclosed", "", "", false, false},
		{"bad tool", "", "", false, false},
		{"Bash(a) extra", "", "", false, false},
	}

	for _, tc := range tests {
		tool, spec, hasSpec, ok := ParseRule(tc.rule)
		if ok != tc.wantOK || tool != tc.wantTool || spec != tc.wantSpec || hasSpec != tc.wantHas {
			t.Errorf("ParseRule(%q) = (%q, %q, %v, %v), want (%q, %q, %v, %v)",
				tc.rule, tool, spec, hasSpec, ok,
				tc.wantTool, tc.wantSpec, tc.wantHas, tc.wantOK)
		}
	}
}

func TestPermissionRulesPrecedence(t *testing.T) {
	rules := PermissionRules{
		Allow: []string{
			"Bash(go test *)",
			"Read(.env)",
			"Glob",
		},
		Ask: []string{
			"Bash(go test -race *)",
			"Glob",
		},
		Deny: []string{
			"Bash(go test -v *)",
			"Read(.env)",
		},
	}

	tests := []struct {
		name   string
		tool   string
		target string
		want   PermissionDecision
	}{
		{"deny beats allow", "read_file", ".env", DecisionDeny},
		{"deny beats ask and allow", "bash", "go test -v ./...", DecisionDeny},
		{"ask beats allow bare tool", "glob", "", DecisionAsk},
		{"ask beats allow specific", "bash", "go test -race ./...", DecisionAsk},
		{"allow matches", "bash", "go test ./internal/policy/...", DecisionAllow},
		{"default is ask", "write_file", "main.go", DecisionAsk},
		{"unmatched bash defaults ask", "bash", "go build ./...", DecisionAsk},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := rules.Evaluate(tc.tool, tc.target)
			if got != tc.want {
				t.Errorf("Evaluate(%q, %q) = %q, want %q", tc.tool, tc.target, got, tc.want)
			}
		})
	}
}

func TestBashWildcardSafety(t *testing.T) {
	rules := PermissionRules{
		Allow: []string{
			"Bash(*)",
			"Bash( * )",
			"Bash(go test *)",
			"Bash(git status)",
		},
	}

	allowed := []string{
		"go test ./internal/tui/...",
		"go test -race -count=1 ./...",
		"git status",
	}
	for _, cmd := range allowed {
		if got := rules.Evaluate("bash", cmd); got != DecisionAllow {
			t.Errorf("expected allow for %q, got %q", cmd, got)
		}
	}

	notAllowed := []string{
		"ls",
		"rm -rf /",
		"git status -s",
		"go test ./...; rm -rf /",
		"go test ./... | cat",
		"go test ./... && echo hi",
		"go test ./... &",
		"go test ./... > out.txt",
		"go test ./... < in.txt",
		"go test `whoami`",
		"go test $(whoami)",
		"go test ./...\nwhoami",
		"go test ./...\rwhoami",
		"",
	}
	for _, cmd := range notAllowed {
		if got := rules.Evaluate("bash", cmd); got != DecisionAsk {
			t.Errorf("expected ask (blocked wildcard) for %q, got %q", cmd, got)
		}
	}
}

func TestPathAndWebFetchMatching(t *testing.T) {
	rules := PermissionRules{
		Deny: []string{
			"Read(.env)",
			"Read(secrets/**)",
			"Read(**/*.pem)",
		},
		Allow: []string{
			"WebFetch(domain:pkg.go.dev)",
			"WebFetch(domain:*.golang.org)",
		},
	}

	pathTests := []struct {
		target string
		want   PermissionDecision
	}{
		{".env", DecisionDeny},
		{"services/api/.env", DecisionDeny},
		{"secrets/token.txt", DecisionDeny},
		{"secrets/nested/deep/key.json", DecisionDeny},
		{"certs/prod/server.pem", DecisionDeny},
		{"server.pem", DecisionDeny},
		{"README.md", DecisionAsk},
		{"secrets-public/info.txt", DecisionAsk},
	}
	for _, tc := range pathTests {
		if got := rules.Evaluate("read_file", tc.target); got != tc.want {
			t.Errorf("Read %q = %q, want %q", tc.target, got, tc.want)
		}
	}

	webTests := []struct {
		target string
		want   PermissionDecision
	}{
		{"https://pkg.go.dev/net/http", DecisionAllow},
		{"http://PKG.GO.DEV:8080/fmt", DecisionAllow},
		{"pkg.go.dev", DecisionAllow},
		{"https://sub.pkg.go.dev/", DecisionAsk},
		{"https://go.golang.org/doc", DecisionAllow},
		{"https://a.b.golang.org/", DecisionAllow},
		{"https://golang.org/", DecisionAsk},
		{"https://evil.com/pkg.go.dev", DecisionAsk},
	}
	for _, tc := range webTests {
		if got := rules.Evaluate("web_fetch", tc.target); got != tc.want {
			t.Errorf("WebFetch %q = %q, want %q", tc.target, got, tc.want)
		}
	}
}

func TestSuggestBashPrefixPattern(t *testing.T) {
	tests := []struct {
		cmd  string
		want string
	}{
		{"go test ./internal/tui/...", "go test *"},
		{"npm run test", "npm run *"},
		{"git status --short", "git status *"},
		{"cargo build --release", "cargo build *"},
		{"pytest tests/unit", "pytest *"},
		{"ls", ""},
		{"", ""},
		{"go test ./... && rm -rf /", ""},
		{"go test ./... | tee log", ""},
		{"echo $(whoami)", ""},
		{"rm -rf /tmp/foo", ""},
		{"sudo apt update", ""},
		{"bash -c 'echo hi'", ""},
		{"curl https://example.com", ""},
		{"python3 script.py", ""},
		{"go -version", ""},
	}

	for _, tc := range tests {
		if got := SuggestBashPrefixPattern(tc.cmd); got != tc.want {
			t.Errorf("SuggestBashPrefixPattern(%q) = %q, want %q", tc.cmd, got, tc.want)
		}
	}
}

func TestHierarchicalLoadAndSaveLocalRule(t *testing.T) {
	homeDir := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("HOME", homeDir)

	// Write global ~/.buddy/permissions.json
	globalDir := filepath.Join(homeDir, ".buddy")
	if err := os.MkdirAll(globalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	globalJSON := `{"allow":["Glob"],"deny":["Read(.env)"]}`
	if err := os.WriteFile(filepath.Join(globalDir, "permissions.json"), []byte(globalJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// Save local rules (including duplicate to verify deduplication).
	if err := SaveLocalRule(workspace, DecisionAllow, "Bash(go test *)"); err != nil {
		t.Fatalf("SaveLocalRule allow: %v", err)
	}
	if err := SaveLocalRule(workspace, DecisionAllow, "Bash(go test *)"); err != nil {
		t.Fatalf("SaveLocalRule duplicate: %v", err)
	}
	if err := SaveLocalRule(workspace, DecisionDeny, "Read(secrets/**)"); err != nil {
		t.Fatalf("SaveLocalRule deny: %v", err)
	}

	// Verify file permissions are 0600.
	localPath := filepath.Join(workspace, ".buddy", "permissions.local.json")
	info, err := os.Stat(localPath)
	if err != nil {
		t.Fatalf("stat local rules: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("local permissions file mode = %o, want 0600", perm)
	}

	// Verify invalid / unsafe saves are rejected.
	if err := SaveLocalRule(workspace, DecisionAllow, "Bash(*)"); err == nil {
		t.Error("expected error saving bare Bash(*)")
	}
	if err := SaveLocalRule(workspace, PermissionDecision("maybe"), "Glob"); err == nil {
		t.Error("expected error for invalid decision")
	}

	// Verify merged load.
	merged, err := LoadRules(workspace)
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	if !slices.Equal(merged.Allow, []string{"Glob", "Bash(go test *)"}) {
		t.Errorf("merged.Allow = %v, want [Glob Bash(go test *)]", merged.Allow)
	}
	if !slices.Equal(merged.Deny, []string{"Read(.env)", "Read(secrets/**)"}) {
		t.Errorf("merged.Deny = %v, want [Read(.env) Read(secrets/**)]", merged.Deny)
	}
	if merged.Evaluate("bash", "go test ./...") != DecisionAllow {
		t.Error("expected merged rules to allow go test")
	}
	if merged.Evaluate("read_file", ".env") != DecisionDeny {
		t.Error("expected merged rules to deny .env")
	}
}

func TestLocalRulesConfinedAgainstSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "permissions.local.json")
	if err := os.WriteFile(outsideFile, []byte(`{"allow":["Bash(echo hi)"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	workspace := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspace, ".buddy")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	if _, err := LoadLocalRules(workspace); err == nil {
		t.Fatal("expected LoadLocalRules to reject symlinked .buddy escaping workspace")
	}
	if err := SaveLocalRule(workspace, DecisionAllow, "Glob"); err == nil {
		t.Fatal("expected SaveLocalRule to reject symlinked .buddy escaping workspace")
	}
}

func TestSaveLocalRuleConcurrent(t *testing.T) {
	workspace := t.TempDir()
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rule := fmt.Sprintf("Bash(echo %d)", idx)
			errs <- SaveLocalRule(workspace, DecisionAllow, rule)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent SaveLocalRule failed: %v", err)
		}
	}
	rules, err := LoadLocalRules(workspace)
	if err != nil {
		t.Fatalf("LoadLocalRules: %v", err)
	}
	if len(rules.Allow) != n {
		t.Fatalf("got %d saved allow rules, want %d: %v", len(rules.Allow), n, rules.Allow)
	}
}

func TestRemoveLocalRule(t *testing.T) {
	workspace := t.TempDir()

	// Missing file returns (false, nil).
	removed, err := RemoveLocalRule(workspace, DecisionAllow, "Glob")
	if err != nil {
		t.Fatalf("RemoveLocalRule on missing file: %v", err)
	}
	if removed {
		t.Fatal("expected removed=false on missing file")
	}

	// Invalid inputs.
	if _, err := RemoveLocalRule(workspace, DecisionAllow, "   "); err == nil {
		t.Fatal("expected error for empty rule")
	}
	if _, err := RemoveLocalRule(workspace, PermissionDecision("maybe"), "Glob"); err == nil {
		t.Fatal("expected error for invalid decision")
	}

	// Seed rules.
	if err := SaveLocalRule(workspace, DecisionAllow, "Glob"); err != nil {
		t.Fatal(err)
	}
	if err := SaveLocalRule(workspace, DecisionAllow, "Bash(go test *)"); err != nil {
		t.Fatal(err)
	}
	if err := SaveLocalRule(workspace, DecisionDeny, "Read(.env)"); err != nil {
		t.Fatal(err)
	}

	// Absent rule returns (false, nil).
	removed, err = RemoveLocalRule(workspace, DecisionAllow, "Bash(ls)")
	if err != nil {
		t.Fatalf("RemoveLocalRule absent: %v", err)
	}
	if removed {
		t.Fatal("expected removed=false for absent rule")
	}

	// Removing from wrong bucket returns (false, nil).
	removed, err = RemoveLocalRule(workspace, DecisionDeny, "Glob")
	if err != nil {
		t.Fatalf("RemoveLocalRule wrong bucket: %v", err)
	}
	if removed {
		t.Fatal("expected removed=false for rule in different bucket")
	}

	// Remove existing rule.
	removed, err = RemoveLocalRule(workspace, DecisionAllow, "Glob")
	if err != nil {
		t.Fatalf("RemoveLocalRule existing: %v", err)
	}
	if !removed {
		t.Fatal("expected removed=true for existing rule")
	}

	// Check file mode remains 0600.
	info, err := os.Stat(filepath.Join(workspace, ".buddy", "permissions.local.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("local permissions file mode after remove = %o, want 0600", perm)
	}

	rules, err := LoadLocalRules(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rules.Allow, []string{"Bash(go test *)"}) {
		t.Errorf("rules.Allow = %v, want [Bash(go test *)]", rules.Allow)
	}
	if !slices.Equal(rules.Deny, []string{"Read(.env)"}) {
		t.Errorf("rules.Deny = %v, want [Read(.env)]", rules.Deny)
	}

	// Removing again returns (false, nil).
	removed, err = RemoveLocalRule(workspace, DecisionAllow, "Glob")
	if err != nil {
		t.Fatalf("RemoveLocalRule second time: %v", err)
	}
	if removed {
		t.Fatal("expected removed=false after already removed")
	}
}

func TestRemoveLocalRuleSymlinkEscapeAndConcurrent(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "permissions.local.json")
	if err := os.WriteFile(outsideFile, []byte(`{"allow":["Glob"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symWS := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(symWS, ".buddy")); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveLocalRule(symWS, DecisionAllow, "Glob"); err == nil {
		t.Fatal("expected RemoveLocalRule to reject symlinked .buddy escaping workspace")
	}

	workspace := t.TempDir()
	const n = 10
	for i := range n {
		if err := SaveLocalRule(workspace, DecisionAllow, fmt.Sprintf("Bash(echo %d)", i)); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, n*2)
	for i := range n {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			removed, err := RemoveLocalRule(workspace, DecisionAllow, fmt.Sprintf("Bash(echo %d)", idx))
			if err != nil {
				errs <- err
			} else if !removed {
				errs <- fmt.Errorf("expected rule %d to be removed", idx)
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			errs <- SaveLocalRule(workspace, DecisionDeny, fmt.Sprintf("Read(file%d)", idx))
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RemoveLocalRule/SaveLocalRule failed: %v", err)
		}
	}
	rules, err := LoadLocalRules(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules.Allow) != 0 {
		t.Errorf("expected all allow rules removed, got %v", rules.Allow)
	}
	if len(rules.Deny) != n {
		t.Errorf("expected %d deny rules, got %d", n, len(rules.Deny))
	}
}
