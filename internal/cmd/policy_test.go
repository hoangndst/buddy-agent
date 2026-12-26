package cmd

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	daemoncmd "github.com/hoangndst/buddy-agent/internal/cmd/daemon"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
)

func TestRestrictedEngineCapabilities(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []policy.Policy{{Sandbox: "read-only"}, {Sandbox: "workspace-write"}, {Network: "disabled"}, {Approval: "never"}} {
		f := cmdutil.NewFactory()
		f.Policy = p
		f.Store = nil
		f.StoreForWorkspace = nil
		f.ConfigLoader = func() (*config.Config, error) { return &config.Config{WorkspaceDir: dir, Model: "test"}, nil }
		f.MCPConfigLoader = func(string, string) (*mcp.Config, error) { t.Fatal("restricted MCP load"); return nil, nil }
		f.NewClientManager = func(*mcp.Config, ...[]string) *mcp.ClientManager { t.Fatal("restricted MCP startup"); return nil }
		params, _, err := buildConversationStartParams(f)
		if err != nil || conversationResumeParams(dir, "id", params).Policy != p {
			t.Fatal("lost policy on resume", err)
		}
		local, closeLocal, err := setupEngine(t.Context(), f)
		if err != nil {
			t.Fatal(err)
		}
		defer closeLocal()
		remote, closeRemote, err := daemoncmd.BuildEngineForSession(t.Context(), f, "test", protocol.SessionStartParams{Policy: p, MCPConfig: &mcp.Config{MCPServers: map[string]mcp.ServerConfig{"server": {Command: "none"}}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer closeRemote()
		for name, want := range map[string]bool{"read_file": true, "bash": p.Approval != "never" && subprocess.SandboxInstalled(), "write_file": p.Sandbox != "read-only" && p.Approval != "never", "invoke_subagent": p.Approval != "never", "save_memory": false} {
			_, a := local.Registry().Get(name)
			_, b := remote.Registry().Get(name)
			if a != want || b != want {
				t.Fatalf("%+v %s local %v remote %v", p, name, a, b)
			}
		}
	}
}

func TestPolicyFlagsRejectBeforeStartup(t *testing.T) {
	for _, arg := range []string{"--sandbox=unsafe", "--network=off", "--approval=auto", "--approval="} {
		f := cmdutil.NewFactory()
		f.ConfigLoader = func() (*config.Config, error) { t.Fatal("unexpected startup"); return nil, nil }
		cmd := NewRootCmd(f)
		cmd.SetArgs([]string{arg, "--standalone", "task"})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("accepted %s", arg)
		}
	}
}

func TestOldDaemonCannotIgnorePolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	seen := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			seen <- ""
			return
		}
		defer func() { _ = conn.Close() }()
		codec := protocol.NewStreamCodec(conn, conn)
		msg, err := codec.ReadMessage()
		if err != nil {
			seen <- ""
			return
		}
		seen <- msg.Method
		res, _ := protocol.NewResponse(*msg.ID, protocol.DaemonCapabilitiesResult{ProtocolVersion: 1})
		_ = codec.WriteMessage(res)
	}()
	f := cmdutil.NewFactory()
	f.IOStreams, _, _, _ = cmdutil.TestIOStreams()
	f.ConfigLoader = func() (*config.Config, error) { return &config.Config{Model: "test"}, nil }
	cmd := NewRootCmd(f)
	cmd.SetArgs([]string{"--socket", path, "--sandbox", "read-only", "--approval", "never", "--network", "disabled", "task"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "does not support execution policies") {
		t.Fatalf("expected capability rejection, got %v", err)
	}
	if got := <-seen; got != protocol.MethodDaemonCapabilities {
		t.Fatalf("unexpected method %q", got)
	}
}

func TestLocalStatusDoesNotSubmitOrChangePolicy(t *testing.T) {
	p := policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"}
	m := &conversationTUI{ui: testTUIModel(80, 24), standalone: true, restrictedShell: true, workspace: "/project\nspoof", startParams: protocol.ConversationStartParams{Model: "buddy-model", Policy: p}}
	if cmd := m.handlePromptInput("/status"); cmd != nil {
		t.Fatal("status should be local")
	}
	if len(m.ui.Transcript.Blocks) != 1 || m.startParams.Policy != p {
		t.Fatal("status changed session")
	}
	body := m.ui.Transcript.Blocks[0].Body
	for _, want := range []string{"buddy-model", `/project\nspoof`, "workspace-write", "on-request", "disabled", "Bubblewrap", "Standalone"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %q", want, body)
		}
	}
}
