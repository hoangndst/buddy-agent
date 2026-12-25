package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/openai/openai-go"
)

type headlessTestProvider struct {
	text string
}

func (p *headlessTestProvider) Protocol() string { return "chat" }

func (p *headlessTestProvider) Generate(_ context.Context, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
	return &provider.GenerateResponse{Content: p.text}, nil
}

func TestRunHeadlessTask_EmitsRealSessionIDBeforeInit(t *testing.T) {
	var out bytes.Buffer
	ws := t.TempDir()
	home := t.TempDir()
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{
			In:     strings.NewReader(""),
			Out:    &out,
			ErrOut: &bytes.Buffer{},
		},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{
				Model:        "test-model",
				MaxSteps:     3,
				WorkspaceDir: ws,
			}, nil
		},
		WorkDir:  func() (string, error) { return ws, nil },
		UserHome: func() (string, error) { return home, nil },
		NewModelProvider: func(_ *config.Config, _ *openai.Client) provider.ModelProvider {
			return &headlessTestProvider{text: "hello headless"}
		},
	}

	if err := runHeadlessTask(t.Context(), f, "say hi", outputFormatStreamJSON, nil, ""); err != nil {
		t.Fatalf("runHeadlessTask: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected at least init and result events, got %q", out.String())
	}

	var initEvt, resultEvt map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &initEvt); err != nil {
		t.Fatalf("decode init event: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &resultEvt); err != nil {
		t.Fatalf("decode result event: %v", err)
	}

	initID, _ := initEvt["session_id"].(string)
	resultID, _ := resultEvt["session_id"].(string)
	if initEvt["type"] != "init" || initID == "" {
		t.Fatalf("expected init event with non-empty session_id, got %+v", initEvt)
	}
	if resultID != initID {
		t.Fatalf("expected result session_id %q to match init session_id %q", resultID, initID)
	}
}

func TestSetupEngineWithEventHandler_ParityWiring(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	store, err := persistence.NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{
			In:     strings.NewReader(""),
			Out:    &bytes.Buffer{},
			ErrOut: &bytes.Buffer{},
		},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{
				Model:        "test-model",
				MaxSteps:     3,
				WorkspaceDir: ws,
			}, nil
		},
		WorkDir:  func() (string, error) { return ws, nil },
		UserHome: func() (string, error) { return home, nil },
		Store: func() (persistence.Store, func(), error) {
			return store, func() {}, nil
		},
		NewModelProvider: func(_ *config.Config, _ *openai.Client) provider.ModelProvider {
			return &headlessTestProvider{text: "ok"}
		},
	}

	eng, cleanup, err := setupEngineWithEventHandler(t.Context(), f, nil)
	if err != nil {
		t.Fatalf("setupEngineWithEventHandler: %v", err)
	}
	defer cleanup()

	if eng.Registry() == nil {
		t.Fatal("expected non-nil tool registry")
	}
	if _, ok := eng.Registry().Get("recall_sessions"); !ok {
		t.Fatal("expected recall_sessions tool to be registered in standalone/headless engine")
	}
}

func TestRootCmd_PrintFromStdin(t *testing.T) {
	var out bytes.Buffer
	ws := t.TempDir()
	home := t.TempDir()
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{
			In:     strings.NewReader("prompt from stdin"),
			Out:    &out,
			ErrOut: &bytes.Buffer{},
		},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{
				Model:        "test-model",
				MaxSteps:     3,
				WorkspaceDir: ws,
			}, nil
		},
		WorkDir:  func() (string, error) { return ws, nil },
		UserHome: func() (string, error) { return home, nil },
		NewModelProvider: func(_ *config.Config, _ *openai.Client) provider.ModelProvider {
			return &headlessTestProvider{text: "done"}
		},
	}

	cmd := NewRootCmd(f)
	cmd.SetArgs([]string{"-p", "-", "--output-format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute(-p -): %v", err)
	}
	var res map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &res); err != nil {
		t.Fatalf("decode json result: %v (raw: %q)", err, out.String())
	}
	if res["text"] != "done" || res["session_id"] == "" {
		t.Fatalf("unexpected headless result: %+v", res)
	}
}

func TestRunHeadlessStream_MultiTurnAndToolArgDelta(t *testing.T) {
	var out bytes.Buffer
	ws := t.TempDir()
	home := t.TempDir()
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{
			In:     strings.NewReader(""),
			Out:    &out,
			ErrOut: &bytes.Buffer{},
		},
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{
				Model:        "test-model",
				MaxSteps:     3,
				WorkspaceDir: ws,
			}, nil
		},
		WorkDir:  func() (string, error) { return ws, nil },
		UserHome: func() (string, error) { return home, nil },
		NewModelProvider: func(_ *config.Config, _ *openai.Client) provider.ModelProvider {
			return &headlessTestProvider{text: "reply"}
		},
	}

	stdin := strings.NewReader("{\"prompt\":\"turn one\"}\n\n{\"prompt\":\"turn two\"}\n")
	if err := RunHeadlessStream(t.Context(), f, stdin, outputFormatStreamJSON); err != nil {
		t.Fatalf("RunHeadlessStream: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected init + 2 result lines, got %d: %s", len(lines), out.String())
	}
	var results []map[string]any
	for _, ln := range lines {
		var evt map[string]any
		if err := json.Unmarshal([]byte(ln), &evt); err != nil {
			t.Fatalf("decode event %q: %v", ln, err)
		}
		if evt["type"] == "result" {
			results = append(results, evt)
		}
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 result events, got %d (%s)", len(results), out.String())
	}
	if results[0]["session_id"] != results[1]["session_id"] {
		t.Fatalf("expected shared session_id across turns, got %v vs %v", results[0]["session_id"], results[1]["session_id"])
	}
}
