package agent

import (
	"context"
	"sync"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type captureRequestProvider struct {
	mu        sync.Mutex
	requests  []provider.GenerateRequest
	responses []*provider.GenerateResponse
}

func (p *captureRequestProvider) Protocol() string { return "capture" }

func (p *captureRequestProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	idx := len(p.requests) - 1
	if idx < len(p.responses) {
		return p.responses[idx], nil
	}
	return &provider.GenerateResponse{Content: "done", Protocol: "capture"}, nil
}

func TestEngine_SetReasoningEffort_ValidationAndConcurrency(t *testing.T) {
	eng := NewEngine(&captureRequestProvider{}, "test-model", 5, tools.NewRegistry(0), nil, nil)

	for _, valid := range []string{"", "none", "low", "medium", "high", " HIGH "} {
		if err := eng.SetReasoningEffort(valid); err != nil {
			t.Fatalf("SetReasoningEffort(%q) unexpected error: %v", valid, err)
		}
	}
	if got := eng.ReasoningEffort(); got != "high" {
		t.Fatalf("ReasoningEffort() = %q, want %q", got, "high")
	}

	for _, invalid := range []string{"xhigh", "max", "ultra", "auto"} {
		if err := eng.SetReasoningEffort(invalid); err == nil {
			t.Fatalf("SetReasoningEffort(%q) expected error", invalid)
		}
	}

	// Concurrent read/write under -race.
	var wg sync.WaitGroup
	efforts := []string{"", "none", "low", "medium", "high"}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = eng.SetReasoningEffort(efforts[(id+j)%len(efforts)])
				_ = eng.ReasoningEffort()
			}
		}(i)
	}
	wg.Wait()
}

func TestEngine_PassesReasoningEffortPendingImagesAndTracksSessionUsage(t *testing.T) {
	prov := &captureRequestProvider{
		responses: []*provider.GenerateResponse{
			{
				Content: "using tool",
				ToolCalls: []provider.ToolCall{
					{ID: "tc_1", Name: "missing_tool", Arguments: `{}`},
				},
				Usage: provider.Usage{
					PromptTokens:     100,
					CompletionTokens: 20,
					ReasoningTokens:  10,
					CacheReadTokens:  40,
					CacheWriteTokens: 15,
					TotalTokens:      130,
				},
				Protocol: "capture",
			},
			{
				Content: "all done",
				Usage: provider.Usage{
					PromptTokens:     150,
					CompletionTokens: 25,
					ReasoningTokens:  5,
					CacheReadTokens:  60,
					CacheWriteTokens: 5,
					TotalTokens:      180,
				},
				Protocol: "capture",
			},
		},
	}

	eng := NewEngine(prov, "test-model", 5, tools.NewRegistry(0), nil, nil)
	if err := eng.SetReasoningEffort("medium"); err != nil {
		t.Fatalf("SetReasoningEffort: %v", err)
	}
	img := provider.ImagePart{
		MIMEType:   "image/png",
		Base64Data: "iVBORw0KGgo=",
		Filename:   "test.png",
	}
	eng.AttachImages([]provider.ImagePart{img})

	out, err := eng.Run(context.Background(), "inspect the screenshot")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if out != "all done" {
		t.Fatalf("output = %q, want %q", out, "all done")
	}

	prov.mu.Lock()
	reqs := append([]provider.GenerateRequest(nil), prov.requests...)
	prov.mu.Unlock()

	if len(reqs) != 2 {
		t.Fatalf("got %d requests, want 2", len(reqs))
	}
	for i, req := range reqs {
		if req.ReasoningEffort != "medium" {
			t.Fatalf("req[%d].ReasoningEffort = %q, want %q", i, req.ReasoningEffort, "medium")
		}
	}
	if len(reqs[0].PendingImages) != 1 || reqs[0].PendingImages[0].Filename != "test.png" {
		t.Fatalf("expected attached image on step 1, got %#v", reqs[0].PendingImages)
	}
	if len(reqs[1].PendingImages) != 0 {
		t.Fatalf("expected attached images to be consumed after step 1, got %#v", reqs[1].PendingImages)
	}

	usage := eng.SessionUsage()
	if usage.PromptTokens != 250 ||
		usage.CompletionTokens != 45 ||
		usage.ReasoningTokens != 15 ||
		usage.CacheReadTokens != 100 ||
		usage.CacheWriteTokens != 20 ||
		usage.TotalTokens != 310 {
		t.Fatalf("unexpected SessionUsage: %+v", usage)
	}
}
