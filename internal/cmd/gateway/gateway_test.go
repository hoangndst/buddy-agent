package gateway

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/gateway"
)

func testFactory(t *testing.T, home string) (*cmdutil.Factory, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	f := &cmdutil.Factory{
		UserHome: func() (string, error) { return home, nil },
		IOStreams: &cmdutil.IOStreams{
			Out:    &out,
			ErrOut: &out,
		},
	}
	return f, &out
}

func TestGatewayPairListRevoke(t *testing.T) {
	home := t.TempDir()
	storePath := filepath.Join(home, ".buddy", "gateway-pairing.json")
	store, err := core.NewPairingStore(storePath)
	if err != nil {
		t.Fatalf("NewPairingStore: %v", err)
	}
	code, err := store.IssueCode("telegram", "12345")
	if err != nil {
		t.Fatalf("IssueCode: %v", err)
	}

	// List shows pending code.
	f, out := testFactory(t, home)
	cmd := NewGatewayCmd(f)
	cmd.SetArgs([]string{"list"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("gateway list (pending): %v", err)
	}
	if !strings.Contains(out.String(), "pending") || !strings.Contains(out.String(), code) {
		t.Fatalf("expected pending code %s in list output, got %q", code, out.String())
	}

	// Pair approves the code.
	f, out = testFactory(t, home)
	cmd = NewGatewayCmd(f)
	cmd.SetArgs([]string{"pair", code})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("gateway pair: %v", err)
	}
	if !strings.Contains(out.String(), "Approved telegram sender 12345") {
		t.Fatalf("unexpected pair output: %q", out.String())
	}

	// List shows approved sender.
	f, out = testFactory(t, home)
	cmd = NewGatewayCmd(f)
	cmd.SetArgs([]string{"list"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("gateway list (approved): %v", err)
	}
	if !strings.Contains(out.String(), "approved") || !strings.Contains(out.String(), "12345") {
		t.Fatalf("expected approved sender in list output, got %q", out.String())
	}

	// Revoke removes approval.
	f, out = testFactory(t, home)
	cmd = NewGatewayCmd(f)
	cmd.SetArgs([]string{"revoke", "telegram", "12345"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("gateway revoke: %v", err)
	}
	if !strings.Contains(out.String(), "Revoked telegram sender 12345") {
		t.Fatalf("unexpected revoke output: %q", out.String())
	}

	// Verify persisted state.
	reloaded, err := core.NewPairingStore(storePath)
	if err != nil {
		t.Fatalf("reload PairingStore: %v", err)
	}
	if reloaded.IsApproved("telegram", "12345") {
		t.Fatal("expected sender to be revoked after gateway revoke")
	}

	// Empty list message.
	f, out = testFactory(t, home)
	cmd = NewGatewayCmd(f)
	cmd.SetArgs([]string{"list"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("gateway list (empty): %v", err)
	}
	if !strings.Contains(out.String(), "No approved senders") {
		t.Fatalf("expected empty message, got %q", out.String())
	}
}
