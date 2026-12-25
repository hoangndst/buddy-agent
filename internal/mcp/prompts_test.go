package mcp

import (
	"context"
	"errors"
	"fmt"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClientManager_ListAndGetPrompts(t *testing.T) {
	ctx := context.Background()

	server := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "prompt-test-server",
		Version: "1.0.0",
	}, nil)

	server.AddPrompt(&sdkmcp.Prompt{
		Name:        "review-pr",
		Title:       "Review Pull Request",
		Description: "Generate a structured PR review",
		Arguments: []*sdkmcp.PromptArgument{
			{Name: "diff", Description: "Git diff text", Required: true},
		},
	}, func(_ context.Context, req *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
		diff := req.Params.Arguments["diff"]
		return &sdkmcp.GetPromptResult{
			Description: "PR review prompt",
			Messages: []*sdkmcp.PromptMessage{
				{
					Role: "user",
					Content: &sdkmcp.TextContent{
						Text: fmt.Sprintf("Please review:\n%s", diff),
					},
				},
			},
		}, nil
	})

	serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect failed: %v", err)
	}
	defer func() { _ = serverSession.Close() }()

	mgr := NewClientManager(nil)
	clientSession, err := mgr.client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect failed: %v", err)
	}
	mgr.mu.Lock()
	mgr.sessions["alpha"] = clientSession
	mgr.mu.Unlock()
	defer func() { _ = mgr.Close() }()

	prompts, err := mgr.ListPrompts(ctx)
	if err != nil {
		t.Fatalf("ListPrompts failed: %v", err)
	}
	if len(prompts) != 1 {
		t.Fatalf("expected 1 prompt, got %d: %+v", len(prompts), prompts)
	}
	p := prompts[0]
	if p.Server != "alpha" || p.Name != "review-pr" || p.Title != "Review Pull Request" || len(p.Arguments) != 1 || !p.Arguments[0].Required {
		t.Fatalf("unexpected PromptInfo: %+v", p)
	}

	res, err := mgr.GetPrompt(ctx, "alpha", "review-pr", map[string]string{"diff": "+fmt.Println(1)"})
	if err != nil {
		t.Fatalf("GetPrompt failed: %v", err)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(res.Messages))
	}
	txt, ok := res.Messages[0].Content.(*sdkmcp.TextContent)
	if !ok || txt.Text != "Please review:\n+fmt.Println(1)" {
		t.Fatalf("unexpected prompt message content: %#v", res.Messages[0].Content)
	}

	if _, err := mgr.GetPrompt(ctx, "missing", "review-pr", nil); !errors.Is(err, ErrServerUnavailable) {
		t.Fatalf("expected ErrServerUnavailable for missing server, got %v", err)
	}

	_ = mgr.Close()
	if _, err := mgr.ListPrompts(ctx); !errors.Is(err, ErrServerUnavailable) {
		t.Fatalf("expected ErrServerUnavailable after Close, got %v", err)
	}
	if _, err := mgr.GetPrompt(ctx, "alpha", "review-pr", nil); !errors.Is(err, ErrServerUnavailable) {
		t.Fatalf("expected ErrServerUnavailable on GetPrompt after Close, got %v", err)
	}
}

func TestClientManager_ListPromptsSkipsUnsupportedServer(t *testing.T) {
	ctx := context.Background()

	// Server with no prompts registered.
	server := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "no-prompts-server",
		Version: "1.0.0",
	}, nil)

	serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect failed: %v", err)
	}
	defer func() { _ = serverSession.Close() }()

	mgr := NewClientManager(nil)
	clientSession, err := mgr.client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect failed: %v", err)
	}
	mgr.mu.Lock()
	mgr.sessions["empty"] = clientSession
	mgr.mu.Unlock()
	defer func() { _ = mgr.Close() }()

	prompts, err := mgr.ListPrompts(ctx)
	if err != nil {
		t.Fatalf("ListPrompts failed: %v", err)
	}
	if len(prompts) != 0 {
		t.Fatalf("expected 0 prompts, got %d", len(prompts))
	}
}
