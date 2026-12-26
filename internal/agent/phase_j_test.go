package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type stubToolArgStreamProvider struct {
	proto string
	reqs  []provider.GenerateRequest
	call  int
}

func (s *stubToolArgStreamProvider) Protocol() string { return s.proto }

func (s *stubToolArgStreamProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	s.reqs = append(s.reqs, req)
	s.call++
	return &provider.GenerateResponse{Content: "done", Protocol: s.proto}, nil
}

func (s *stubToolArgStreamProvider) GenerateStream(_ context.Context, req provider.GenerateRequest, _ func(string) error) (*provider.GenerateResponse, error) {
	return s.Generate(context.Background(), req)
}

func (s *stubToolArgStreamProvider) GenerateStreamWithCallbacks(_ context.Context, req provider.GenerateRequest, cb provider.StreamCallbacks) (*provider.GenerateResponse, error) {
	s.reqs = append(s.reqs, req)
	s.call++
	if s.call == 1 && cb.OnToolArgDelta != nil {
		cb.OnToolArgDelta("tc_1", "read_file", `{"path":`)
		cb.OnToolArgDelta("tc_1", "read_file", `"pixel.png"}`)
		return &provider.GenerateResponse{
			ToolCalls: []provider.ToolCall{
				{ID: "tc_1", Name: "read_file", Arguments: `{"path":"pixel.png"}`},
			},
			Protocol: s.proto,
		}, nil
	}
	return &provider.GenerateResponse{Content: "I see a 1x1 PNG", Protocol: s.proto}, nil
}

func TestSetModelProviderWithConfig(t *testing.T) {
	p1 := &stubToolArgStreamProvider{proto: "anthropic"}
	p2 := &stubToolArgStreamProvider{proto: "chat"}
	eng := NewEngine(p1, "claude-3-5-sonnet", 5, tools.NewRegistry(1000), nil, nil,
		WithProviderMetadata("https://api.anthropic.com", "anthropic", 10000),
	)
	if eng.ProviderAPIType() != "anthropic" || eng.ProviderBaseURL() != "https://api.anthropic.com" {
		t.Fatalf("unexpected initial metadata: %q %q", eng.ProviderAPIType(), eng.ProviderBaseURL())
	}

	eng.SetModelProviderWithConfig(p2, "gpt-4o", "openai", "https://api.openai.com/v1")
	if eng.ModelName() != "gpt-4o" {
		t.Fatalf("expected gpt-4o, got %q", eng.ModelName())
	}
	if eng.ProviderAPIType() != "openai" || eng.ProviderBaseURL() != "https://api.openai.com/v1" {
		t.Fatalf("unexpected swapped metadata: %q %q", eng.ProviderAPIType(), eng.ProviderBaseURL())
	}
}

func TestEngineStreamsToolArgDeltaAndAttachesReadImage(t *testing.T) {
	ws := t.TempDir()
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
	if err := os.WriteFile(filepath.Join(ws, "pixel.png"), pngBytes, 0644); err != nil {
		t.Fatal(err)
	}

	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewReadFileTool(ws))

	prov := &stubToolArgStreamProvider{proto: "anthropic"}
	var argDeltas []Event
	eng := NewEngine(prov, "claude", 5, reg, nil, func(ev Event) {
		if ev.Type == EventToolArgDelta {
			argDeltas = append(argDeltas, ev)
		}
	}, WithWorkspaceDir(ws))

	out, err := eng.Run(context.Background(), "inspect pixel.png")
	if err != nil {
		t.Fatalf("engine run failed: %v", err)
	}
	if out != "I see a 1x1 PNG" {
		t.Fatalf("unexpected output: %q", out)
	}
	if len(argDeltas) != 2 {
		t.Fatalf("expected 2 EventToolArgDelta events, got %d", len(argDeltas))
	}
	if argDeltas[0].ToolCallID != "tc_1" || argDeltas[0].ToolName != "read_file" || argDeltas[0].ToolArgs != `{"path":` {
		t.Fatalf("unexpected first arg delta: %+v", argDeltas[0])
	}
	if argDeltas[0].ActivityID.ToolCallID != "tc_1" || argDeltas[0].ActivityID.Step != 1 {
		t.Fatalf("expected ActivityID to be populated on EventToolArgDelta, got %+v", argDeltas[0].ActivityID)
	}
	if len(prov.reqs) != 2 {
		t.Fatalf("expected 2 LLM calls, got %d", len(prov.reqs))
	}
	if len(prov.reqs[1].PendingImages) != 1 || prov.reqs[1].PendingImages[0].MIMEType != "image/png" {
		b, _ := json.Marshal(prov.reqs[1].PendingImages)
		t.Fatalf("expected image/png attached on next turn, got %s", string(b))
	}
}

func TestExtractModifiedToolPaths_IncludesNotebookEdit(t *testing.T) {
	paths := extractModifiedToolPaths("/repo", "notebook_edit", json.RawMessage(`{"path":"analysis/demo.ipynb"}`))
	if len(paths) != 1 || paths[0] != "analysis/demo.ipynb" {
		t.Fatalf("expected notebook_edit path tracked, got %v", paths)
	}
}
