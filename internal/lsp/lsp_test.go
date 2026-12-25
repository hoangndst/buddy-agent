package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/tools"
)

// TestHelperMockLSPProcess acts as a real child-process mock LSP server when
// invoked with BUDDY_TEST_MOCK_LSP=1. This lets tests exercise real stdio pipes,
// stderr capture, clean shutdown/exit, and abrupt server crash recovery.
func TestHelperMockLSPProcess(t *testing.T) {
	if os.Getenv("BUDDY_TEST_MOCK_LSP") != "1" {
		return
	}
	_, _ = fmt.Fprintln(os.Stderr, "mock-lsp-process: starting")
	runMockServerLoop(os.Stdin, os.Stdout, os.Getenv("BUDDY_TEST_CRASH_ON_HOVER") == "1")
	os.Exit(0)
}

// TestHelperEnvCheckLSPProcess verifies that StartProcess strips secret environment variables.
func TestHelperEnvCheckLSPProcess(t *testing.T) {
	args := flag.Args()
	if len(args) == 0 || args[0] != "buddy-lsp-env-check" {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "OPENAI_API_KEY=%q\n", os.Getenv("OPENAI_API_KEY"))
	os.Exit(0)
}

func runMockServerLoop(r io.Reader, w io.Writer, crashOnHover bool) {
	br := bufio.NewReader(r)
	var writeMu sync.Mutex
	send := func(msg rpcMessage) {
		payload, err := json.Marshal(msg)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = writeFrame(w, payload)
	}

	docs := make(map[string]string)
	docVersions := make(map[string]int)

	for {
		payload, err := readFrame(br)
		if err != nil {
			return
		}
		var msg rpcMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			continue
		}

		switch msg.Method {
		case "initialize":
			// Send a server-to-client request before replying to verify the client handles it.
			send(rpcMessage{
				JSONRPC: "2.0",
				ID:      json.RawMessage(`"srv-cfg-1"`),
				Method:  "workspace/configuration",
				Params:  json.RawMessage(`{"items":[{"section":"gopls"}]}`),
			})
			res, _ := json.Marshal(InitializeResult{
				Capabilities: map[string]any{
					"textDocumentSync":   1,
					"hoverProvider":      true,
					"definitionProvider": true,
					"referencesProvider": true,
				},
				ServerInfo: &ClientInfo{Name: "mock-lsp", Version: "0.1"},
			})
			send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "initialized":
			// no-op

		case "textDocument/didOpen":
			var p DidOpenTextDocumentParams
			if err := json.Unmarshal(msg.Params, &p); err == nil {
				docs[p.TextDocument.URI] = p.TextDocument.Text
				docVersions[p.TextDocument.URI] = p.TextDocument.Version
				publishMockDiagnostics(send, p.TextDocument.URI, p.TextDocument.Version, p.TextDocument.Text)
			}

		case "textDocument/didChange":
			var p DidChangeTextDocumentParams
			if err := json.Unmarshal(msg.Params, &p); err == nil && len(p.ContentChanges) > 0 {
				text := p.ContentChanges[len(p.ContentChanges)-1].Text
				docs[p.TextDocument.URI] = text
				docVersions[p.TextDocument.URI] = p.TextDocument.Version
				publishMockDiagnostics(send, p.TextDocument.URI, p.TextDocument.Version, text)
			}

		case "textDocument/definition":
			var p TextDocumentPositionParams
			_ = json.Unmarshal(msg.Params, &p)
			// Return LocationLink to verify LocationLink normalization.
			links := []LocationLink{
				{
					TargetURI: p.TextDocument.URI,
					TargetRange: Range{
						Start: Position{Line: 2, Character: 5},
						End:   Position{Line: 2, Character: 10},
					},
					TargetSelectionRange: Range{
						Start: Position{Line: 2, Character: 5},
						End:   Position{Line: 2, Character: 10},
					},
				},
			}
			res, _ := json.Marshal(links)
			send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "textDocument/references":
			var p ReferenceParams
			_ = json.Unmarshal(msg.Params, &p)
			locs := []Location{
				{URI: p.TextDocument.URI, Range: Range{Start: Position{Line: 2, Character: 5}, End: Position{Line: 2, Character: 10}}},
				{URI: p.TextDocument.URI, Range: Range{Start: Position{Line: 5, Character: 1}, End: Position{Line: 5, Character: 6}}},
				{URI: p.TextDocument.URI, Range: Range{Start: Position{Line: 6, Character: 1}, End: Position{Line: 6, Character: 6}}},
			}
			res, _ := json.Marshal(locs)
			send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "textDocument/hover":
			if crashOnHover {
				_, _ = fmt.Fprintln(os.Stderr, "mock-lsp-process: simulating crash on hover")
				os.Exit(2)
			}
			var p TextDocumentPositionParams
			_ = json.Unmarshal(msg.Params, &p)
			ver := docVersions[p.TextDocument.URI]
			hover := Hover{
				Contents: json.RawMessage(fmt.Sprintf(`{"kind":"markdown","value":"func Greet(name string) string (v%d)"}`, ver)),
			}
			res, _ := json.Marshal(hover)
			send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "shutdown":
			send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage("null")})

		case "exit":
			return
		}
	}
}

func publishMockDiagnostics(send func(rpcMessage), uri string, version int, text string) {
	var diags []Diagnostic
	if strings.Contains(text, "BROKEN") {
		diags = append(diags, Diagnostic{
			Range: Range{
				Start: Position{Line: 1, Character: 0},
				End:   Position{Line: 1, Character: 6},
			},
			Severity: SeverityError,
			Source:   "mock-gopls",
			Message:  fmt.Sprintf("undefined: BROKEN (v%d)", version),
		})
	}
	params, _ := json.Marshal(PublishDiagnosticsParams{
		URI:         uri,
		Version:     &version,
		Diagnostics: diags,
	})
	send(rpcMessage{
		JSONRPC: "2.0",
		Method:  "textDocument/publishDiagnostics",
		Params:  params,
	})
}

func newInProcessMockStarter(startCount *atomic.Int32) ClientStarter {
	return func(_ context.Context, _ ServerConfig, _ string, handler NotificationHandler) (*Client, error) {
		if startCount != nil {
			startCount.Add(1)
		}
		clientToServerR, clientToServerW := io.Pipe()
		serverToClientR, serverToClientW := io.Pipe()

		go func() {
			defer func() {
				_ = serverToClientW.Close()
				_ = clientToServerR.Close()
			}()
			runMockServerLoop(clientToServerR, serverToClientW, false)
		}()

		closeFn := func() error {
			_ = clientToServerW.Close()
			_ = serverToClientR.Close()
			return nil
		}
		return NewClientFromStreams(serverToClientR, clientToServerW, nil, closeFn, handler), nil
	}
}

func TestClientFramingCancellationAndStderr(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	stderrR, stderrW := io.Pipe()

	cancelled := make(chan int64, 1)
	notifCh := make(chan string, 1)

	go func() {
		defer func() {
			_ = s2cW.Close()
			_ = c2sR.Close()
		}()
		_, _ = io.WriteString(stderrW, "stderr line 1\n")
		_ = stderrW.Close()

		br := bufio.NewReader(c2sR)
		var writeMu sync.Mutex
		send := func(m rpcMessage) {
			b, _ := json.Marshal(m)
			writeMu.Lock()
			_ = writeFrame(s2cW, b)
			writeMu.Unlock()
		}

		for {
			payload, err := readFrame(br)
			if err != nil {
				return
			}
			var msg rpcMessage
			if err := json.Unmarshal(payload, &msg); err != nil {
				continue
			}
			switch msg.Method {
			case "fast":
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`"ok-fast"`)})
				send(rpcMessage{JSONRPC: "2.0", Method: "custom/event", Params: json.RawMessage(`{"x":1}`)})
			case "slow":
				// Never reply so caller's context cancels and sends $/cancelRequest.
			case "$/cancelRequest":
				var p struct {
					ID int64 `json:"id"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				cancelled <- p.ID
			case "shutdown":
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage("null")})
			case "exit":
				return
			}
		}
	}()

	client := NewClientFromStreams(s2cR, c2sW, stderrR, func() error {
		_ = c2sW.Close()
		_ = s2cR.Close()
		return nil
	}, func(method string, _ json.RawMessage) {
		notifCh <- method
	})
	defer func() { _ = client.Shutdown(context.Background()) }()

	var out string
	if err := client.Call(context.Background(), "fast", nil, &out); err != nil {
		t.Fatalf("fast call failed: %v", err)
	}
	if out != "ok-fast" {
		t.Fatalf("got %q, want ok-fast", out)
	}

	select {
	case m := <-notifCh:
		if m != "custom/event" {
			t.Fatalf("unexpected notification %q", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for notification")
	}

	cancelCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	err := client.Call(cancelCtx, "slow", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}

	select {
	case id := <-cancelled:
		if id <= 0 {
			t.Fatalf("expected positive cancelled id, got %d", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected $/cancelRequest notification")
	}

	if !strings.Contains(client.Stderr(), "stderr line 1") {
		t.Fatalf("expected stderr capture, got %q", client.Stderr())
	}
}

func TestManagerOperationsAndDocumentVersioning(t *testing.T) {
	ws := t.TempDir()
	sampleFile := filepath.Join(ws, "main.go")
	initialCode := "package main\n\nfunc Greet(name string) string {\n\treturn BROKEN\n}\n\nfunc main() {\n\tGreet(\"world\")\n}\n"
	if err := os.WriteFile(sampleFile, []byte(initialCode), 0644); err != nil {
		t.Fatal(err)
	}

	var starts atomic.Int32
	mgr := NewManager(ManagerConfig{
		IdleTimeout:    -1,
		DiagnosticWait: 500 * time.Millisecond,
		StartClient:    newInProcessMockStarter(&starts),
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	ctx := context.Background()

	// Concurrent first access should only spawn ONE warm server (single-flight).
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := mgr.Hover(ctx, ws, sampleFile, 2, 5); err != nil {
				t.Errorf("concurrent hover failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := starts.Load(); got != 1 {
		t.Fatalf("expected exactly 1 server start across concurrent requests, got %d", got)
	}

	// Diagnostics should contain BROKEN (v1).
	diags, err := mgr.Diagnostics(ctx, ws, sampleFile)
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	if len(diags) != 1 || len(diags[0].Diagnostics) != 1 {
		t.Fatalf("expected 1 diagnostic, got %+v", diags)
	}
	if !strings.Contains(diags[0].Diagnostics[0].Message, "BROKEN (v1)") {
		t.Fatalf("unexpected diagnostic message: %q", diags[0].Diagnostics[0].Message)
	}

	// Modify file on disk -> Manager should detect hash change and send didChange (v2), clearing error.
	fixedCode := strings.ReplaceAll(initialCode, "BROKEN", `"hi " + name`)
	if err := os.WriteFile(sampleFile, []byte(fixedCode), 0644); err != nil {
		t.Fatal(err)
	}

	diags2, err := mgr.Diagnostics(ctx, ws, sampleFile)
	if err != nil {
		t.Fatalf("Diagnostics after fix failed: %v", err)
	}
	if len(diags2) != 1 || len(diags2[0].Diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics after fix, got %+v", diags2)
	}

	hoverText, err := mgr.Hover(ctx, ws, sampleFile, 2, 5)
	if err != nil {
		t.Fatalf("Hover after fix failed: %v", err)
	}
	if !strings.Contains(hoverText, "(v2)") {
		t.Fatalf("expected hover to reflect document version v2, got %q", hoverText)
	}

	// Definition & References
	locs, err := mgr.Definition(ctx, ws, sampleFile, 7, 1)
	if err != nil {
		t.Fatalf("Definition failed: %v", err)
	}
	if len(locs) != 1 || locs[0].Range.Start.Line != 2 {
		t.Fatalf("unexpected definition locations: %+v", locs)
	}

	refs, err := mgr.References(ctx, ws, sampleFile, 2, 5, true)
	if err != nil {
		t.Fatalf("References failed: %v", err)
	}
	if len(refs) != 3 {
		t.Fatalf("expected 3 references, got %d", len(refs))
	}
}

func TestManagerCrashRecoverySubprocess(t *testing.T) {
	ws := t.TempDir()
	sampleFile := filepath.Join(ws, "crash.go")
	if err := os.WriteFile(sampleFile, []byte("package main\nfunc A() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var starts atomic.Int32
	mgr := NewManager(ManagerConfig{
		IdleTimeout:    -1,
		DiagnosticWait: 300 * time.Millisecond,
		StartClient: func(ctx context.Context, _ ServerConfig, dir string, handler NotificationHandler) (*Client, error) {
			attempt := starts.Add(1)
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMockLSPProcess$")
			cmd.Dir = dir
			env := append(os.Environ(), "BUDDY_TEST_MOCK_LSP=1")
			if attempt == 1 {
				// First server instance will crash on hover!
				env = append(env, "BUDDY_TEST_CRASH_ON_HOVER=1")
			}
			cmd.Env = env

			stdin, err := cmd.StdinPipe()
			if err != nil {
				return nil, err
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				return nil, err
			}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				return nil, err
			}
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			waitDone := make(chan error, 1)
			go func() { waitDone <- cmd.Wait() }()
			var once sync.Once
			closeFn := func() error {
				var err error
				once.Do(func() {
					_ = stdin.Close()
					select {
					case err = <-waitDone:
					case <-time.After(2 * time.Second):
						if cmd.Process != nil {
							_ = cmd.Process.Kill()
						}
						err = <-waitDone
					}
				})
				return err
			}
			return NewClientFromStreams(stdout, stdin, stderr, closeFn, handler), nil
		},
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	ctx := context.Background()

	// 1st call: Definition succeeds on attempt 1.
	if _, err := mgr.Definition(ctx, ws, sampleFile, 1, 5); err != nil {
		t.Fatalf("initial definition failed: %v", err)
	}

	// 2nd call: Hover triggers server crash on attempt 1.
	if _, err := mgr.Hover(ctx, ws, sampleFile, 1, 5); err == nil {
		t.Fatal("expected hover to fail when mock server crashes")
	}

	// 3rd call: Manager detects dead server, restarts attempt 2 (without crash flag), and succeeds!
	text, err := mgr.Hover(ctx, ws, sampleFile, 1, 5)
	if err != nil {
		t.Fatalf("hover after crash recovery failed: %v", err)
	}
	if !strings.Contains(text, "Greet") {
		t.Fatalf("unexpected hover text after recovery: %q", text)
	}
	if got := starts.Load(); got != 2 {
		t.Fatalf("expected 2 server starts (initial + crash recovery), got %d", got)
	}
}

func TestManagerMissingBinaryGracefulFallback(t *testing.T) {
	ws := t.TempDir()
	goFile := filepath.Join(ws, "app.go")
	if err := os.WriteFile(goFile, []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		IdleTimeout: -1,
		LookPath: func(file string) (string, error) {
			return "", fmt.Errorf("%s: %w", file, exec.ErrNotFound)
		},
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	// Direct Manager API returns ErrServerUnavailable.
	_, err := mgr.Hover(context.Background(), ws, goFile, 0, 0)
	if !errors.Is(err, ErrServerUnavailable) {
		t.Fatalf("expected ErrServerUnavailable, got %v", err)
	}

	// All 4 Buddy tools gracefully return an "unavailable" message instead of crashing.
	for _, tool := range NewTools(mgr, ws) {
		var args string
		switch tool.Name() {
		case "lsp_diagnostics":
			args = `{"file":"app.go"}`
		case "lsp_rename":
			args = `{"file":"app.go","line":1,"character":1,"new_name":"renamed"}`
		default:
			args = `{"file":"app.go","line":1,"character":1}`
		}
		out, err := tool.Execute(context.Background(), json.RawMessage(args))
		if err != nil {
			t.Fatalf("tool %s returned error on missing binary: %v", tool.Name(), err)
		}
		if tool.Name() == "lsp_workspace_diagnostics" {
			if !strings.Contains(strings.ToLower(out), "no cached workspace diagnostics") && !strings.Contains(strings.ToLower(out), "unavailable") {
				t.Fatalf("tool %s unexpected output on missing binary: %q", tool.Name(), out)
			}
			continue
		}
		if !strings.Contains(strings.ToLower(out), "unavailable") {
			t.Fatalf("tool %s expected 'unavailable' in output, got %q", tool.Name(), out)
		}
	}
}

func TestManagerIdleReaper(t *testing.T) {
	ws := t.TempDir()
	goFile := filepath.Join(ws, "idle.go")
	if err := os.WriteFile(goFile, []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		IdleTimeout:       120 * time.Millisecond,
		IdleCheckInterval: 40 * time.Millisecond,
		StartClient:       newInProcessMockStarter(nil),
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	if _, err := mgr.Hover(context.Background(), ws, goFile, 0, 0); err != nil {
		t.Fatalf("hover failed: %v", err)
	}
	if mgr.ActiveServers() != 1 {
		t.Fatalf("expected 1 active server, got %d", mgr.ActiveServers())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.ActiveServers() == 0 {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("expected idle server to be reaped, still have %d active", mgr.ActiveServers())
}

func TestToolsEndToEndAndWorkspaceConfinement(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	outsideFile := filepath.Join(outside, "secret.go")
	if err := os.WriteFile(outsideFile, []byte("package secret\n"), 0644); err != nil {
		t.Fatal(err)
	}

	sampleFile := filepath.Join(ws, "main.go")
	code := "package main\n\nfunc Greet(name string) string {\n\treturn BROKEN\n}\n\nfunc main() {\n\tGreet(\"hi\")\n}\n"
	if err := os.WriteFile(sampleFile, []byte(code), 0644); err != nil {
		t.Fatal(err)
	}

	// Symlink inside workspace pointing outside workspace must be blocked.
	escapeLink := filepath.Join(ws, "escape.go")
	_ = os.Symlink(outsideFile, escapeLink)

	// Broken symlink inside workspace pointing outside workspace must also be blocked.
	brokenEscapeLink := filepath.Join(ws, "broken_escape.go")
	_ = os.Symlink(filepath.Join(outside, "nonexistent.go"), brokenEscapeLink)

	mgr := NewManager(ManagerConfig{
		IdleTimeout:    -1,
		DiagnosticWait: 500 * time.Millisecond,
		StartClient:    newInProcessMockStarter(nil),
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	reg := tools.NewRegistry(10000)
	RegisterTools(reg, mgr, ws)

	if len(reg.Tools()) != 9 {
		t.Fatalf("expected 9 registered LSP tools, got %d", len(reg.Tools()))
	}
	if len(reg.OpenAITools()) != 9 {
		t.Fatalf("expected 9 OpenAI tool schemas, got %d", len(reg.OpenAITools()))
	}

	// Verify read-only (except lsp_rename) & workspace-confined markers on all 9 tools.
	for _, tool := range reg.Tools() {
		ro, ok := tool.(interface{ ReadOnly() bool })
		if tool.Name() == "lsp_rename" {
			if ok && ro.ReadOnly() {
				t.Fatalf("tool %s must not be marked ReadOnly() == true", tool.Name())
			}
		} else if !ok || !ro.ReadOnly() {
			t.Fatalf("tool %s is not marked ReadOnly() == true", tool.Name())
		}
		wc, ok := tool.(interface{ WorkspaceConfined() bool })
		if !ok || !wc.WorkspaceConfined() {
			t.Fatalf("tool %s is not marked WorkspaceConfined() == true", tool.Name())
		}
	}

	ctx := context.Background()

	// 1. lsp_diagnostics (file)
	diagOut, err := NewDiagnosticsTool(mgr, ws).Execute(ctx, json.RawMessage(`{"file":"main.go"}`))
	if err != nil {
		t.Fatalf("lsp_diagnostics failed: %v", err)
	}
	if !strings.Contains(diagOut, "main.go:2:1 [error] (mock-gopls) undefined: BROKEN") {
		t.Fatalf("unexpected diagnostics output: %q", diagOut)
	}

	// 1b. lsp_diagnostics (workspace-wide)
	wsDiagOut, err := NewDiagnosticsTool(mgr, ws).Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("workspace lsp_diagnostics failed: %v", err)
	}
	if !strings.Contains(wsDiagOut, "main.go:2:1 [error]") {
		t.Fatalf("unexpected workspace diagnostics output: %q", wsDiagOut)
	}

	// 2. lsp_definition (returns location + snippet)
	defOut, err := NewDefinitionTool(mgr, ws).Execute(ctx, json.RawMessage(`{"file":"main.go","line":8,"character":2}`))
	if err != nil {
		t.Fatalf("lsp_definition failed: %v", err)
	}
	if !strings.Contains(defOut, "main.go:3:6") || !strings.Contains(defOut, "func Greet") {
		t.Fatalf("unexpected definition output:\n%s", defOut)
	}

	// 3. lsp_references (verify limit capping)
	refOut, err := NewReferencesTool(mgr, ws).Execute(ctx, json.RawMessage(`{"file":"main.go","line":3,"character":6,"limit":2}`))
	if err != nil {
		t.Fatalf("lsp_references failed: %v", err)
	}
	if !strings.Contains(refOut, "1 more references omitted; showing 2 of 3") {
		t.Fatalf("expected capped references output, got:\n%s", refOut)
	}

	// 4. lsp_hover
	hoverOut, err := NewHoverTool(mgr, ws).Execute(ctx, json.RawMessage(`{"file":"main.go","line":3,"character":6}`))
	if err != nil {
		t.Fatalf("lsp_hover failed: %v", err)
	}
	if !strings.Contains(hoverOut, "func Greet(name string) string") {
		t.Fatalf("unexpected hover output: %q", hoverOut)
	}

	// 5. Workspace confinement checks (path traversal, absolute outside path, symlink escape, broken symlink escape)
	badPaths := []string{"../secret.go", outsideFile, "escape.go", "broken_escape.go"}
	for _, bad := range badPaths {
		args, _ := json.Marshal(map[string]any{"file": bad, "line": 1, "character": 1})
		if _, err := NewHoverTool(mgr, ws).Execute(ctx, args); err == nil {
			t.Fatalf("expected workspace confinement error for %q, got nil", bad)
		}
		diagArgs, _ := json.Marshal(map[string]any{"file": bad})
		if _, err := NewDiagnosticsTool(mgr, ws).Execute(ctx, diagArgs); err == nil {
			t.Fatalf("expected diagnostics workspace confinement error for %q, got nil", bad)
		}
	}
}

func TestStartProcessFiltersSecretEnvVars(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret-must-not-leak")
	ws := t.TempDir()

	client, err := StartProcess(
		context.Background(),
		os.Args[0],
		[]string{"-test.run=^TestHelperEnvCheckLSPProcess$", "--", "buddy-lsp-env-check"},
		ws,
		nil,
	)
	if err != nil {
		t.Fatalf("StartProcess failed: %v", err)
	}
	defer func() { _ = client.Shutdown(context.Background()) }()

	select {
	case <-client.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for env-check helper process")
	}
	// Ensure stderr capture finishes draining.
	_ = client.Shutdown(context.Background())

	stderr := client.Stderr()
	if strings.Contains(stderr, "sk-secret-must-not-leak") {
		t.Fatalf("secret env var leaked into LSP server process: %q", stderr)
	}
	if !strings.Contains(stderr, `OPENAI_API_KEY=""`) {
		t.Fatalf("expected OPENAI_API_KEY to be empty in child env, got stderr: %q", stderr)
	}
}
