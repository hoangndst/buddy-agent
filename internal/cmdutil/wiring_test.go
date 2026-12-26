package cmdutil_test

import (
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/policy"
)

func TestFactory_NewModelProviderUsesRetryAndSupportsNativeProviders(t *testing.T) {
	f := cmdutil.NewFactory()

	cases := []struct {
		name         string
		cfg          *config.Config
		wantProtocol string
	}{
		{
			name:         "anthropic",
			cfg:          &config.Config{APIType: "anthropic", APIKey: "sk-ant-test"},
			wantProtocol: "anthropic",
		},
		{
			name:         "gemini",
			cfg:          &config.Config{APIType: "gemini", APIKey: "gem-test"},
			wantProtocol: "gemini",
		},
		{
			name:         "openai chat",
			cfg:          &config.Config{APIType: "chat", APIKey: "sk-test"},
			wantProtocol: "chat",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := f.NewModelProvider(tc.cfg, nil)
			if _, ok := prov.(*provider.RetryProvider); !ok {
				t.Fatalf("expected *provider.RetryProvider wrapper, got %T", prov)
			}
			if got := prov.Protocol(); got != tc.wantProtocol {
				t.Fatalf("Protocol() = %q, want %q", got, tc.wantProtocol)
			}
		})
	}
}

func TestNativeToolsRegistersSkillsAndLSPWithPolicyGating(t *testing.T) {
	dir := t.TempDir()
	mem := memory.NewManager(dir)

	fullReg := cmdutil.NativeTools(policy.Policy{Sandbox: "full-access", Approval: "on-request", Network: "enabled"}, dir, 10000, nil, mem)
	for _, want := range []string{"load_skill", "manage_skill", "lsp_diagnostics", "lsp_definition", "lsp_references", "lsp_hover"} {
		if _, ok := fullReg.Get(want); !ok {
			t.Fatalf("expected full-access NativeTools to include %q", want)
		}
	}

	roReg := cmdutil.NativeTools(policy.Policy{Sandbox: "read-only", Approval: "on-request", Network: "disabled"}, dir, 10000, nil, mem)
	for _, want := range []string{"load_skill", "lsp_diagnostics", "lsp_definition", "lsp_references", "lsp_hover"} {
		if _, ok := roReg.Get(want); !ok {
			t.Fatalf("expected read-only NativeTools to include %q", want)
		}
	}
	if _, ok := roReg.Get("manage_skill"); ok {
		t.Fatal("expected read-only NativeTools to omit manage_skill")
	}
}

func TestNativeToolsWithCleanup_ReturnsIdempotentCleanup(t *testing.T) {
	dir := t.TempDir()
	mem := memory.NewManager(dir)
	reg, cleanup, err := cmdutil.NativeToolsWithCleanup(
		policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "enabled"},
		dir, 10000, nil, mem,
	)
	if err != nil {
		t.Fatalf("NativeToolsWithCleanup error: %v", err)
	}
	if reg == nil || cleanup == nil {
		t.Fatalf("expected non-nil registry and cleanup, got reg_nil=%v cleanup_nil=%v", reg == nil, cleanup == nil)
	}
	// Cleanup must be safe to call multiple times.
	cleanup()
	cleanup()
}
