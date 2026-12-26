package daemon

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type keepaliveTestProvider struct{}

func (p *keepaliveTestProvider) Generate(_ context.Context, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
	return &provider.GenerateResponse{Content: "ok"}, nil
}

func (p *keepaliveTestProvider) Protocol() string { return "anthropic" }

func newKeepaliveTestWorker(t *testing.T, convID, apiType, baseURL string) *ConversationWorker {
	t.Helper()
	store, err := persistence.NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ws := t.TempDir()
	turnID := "turn-" + convID
	fp := persistence.SubmissionFingerprint("hi", persistence.SubmissionQueue)
	started, err := store.CreateConversation(t.Context(), &persistence.ConversationStartRequest{
		Session: persistence.SessionRecord{ID: convID, WorkingDir: ws, Model: "test-model"},
		StartID: "start-" + convID, PayloadFingerprint: fp,
		FirstSubmission: persistence.SubmissionRecord{
			SubmissionID: "sub-" + convID, Prompt: "hi", Mode: persistence.SubmissionQueue,
			PayloadFingerprint: fp, TurnID: &turnID,
		},
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	prov := &keepaliveTestProvider{}
	eng := agent.NewEngine(prov, "test-model", 5, tools.NewRegistry(1000), nil, nil,
		agent.WithStore(store), agent.WithWorkspaceDir(ws), agent.WithSessionIDOverride(started.ConversationID))
	eng.SetModelProviderWithConfig(prov, "test-model", apiType, baseURL)

	hist, err := eng.NewHistorySession("hi")
	if err != nil {
		t.Fatalf("NewHistorySession: %v", err)
	}
	rt, err := agent.NewConversationRuntime(t.Context(), eng, store, started.ConversationID, started.SubmissionID, hist)
	if err != nil {
		t.Fatalf("NewConversationRuntime: %v", err)
	}
	w, err := NewConversationWorker(t.Context(), started.ConversationID, eng, rt, nil, nil)
	if err != nil {
		t.Fatalf("NewConversationWorker: %v", err)
	}
	return w
}

func TestConversationWorkerCacheKeepalive(t *testing.T) {
	t.Setenv("BUDDY_CACHE_KEEPALIVE", "true")
	w := newKeepaliveTestWorker(t, "conv-keepalive", "anthropic", "https://api.anthropic.com")

	var pings atomic.Int32
	w.cacheKeepaliveEvery = 15 * time.Millisecond
	w.cacheKeepalivePing = func(context.Context) error {
		pings.Add(1)
		return nil
	}
	w.startCacheKeepalive(w.engine)

	deadline := time.Now().Add(500 * time.Millisecond)
	for pings.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	w.Evict()

	got := pings.Load()
	if got < 2 {
		t.Fatalf("expected at least 2 cache keepalive pings, got %d", got)
	}
	time.Sleep(40 * time.Millisecond)
	if pings.Load() != got {
		t.Fatalf("expected keepalive pings to stop after Evict(), before=%d after=%d", got, pings.Load())
	}
}

func TestConversationWorkerCacheKeepaliveDisabledForNonAnthropic(t *testing.T) {
	t.Setenv("BUDDY_CACHE_KEEPALIVE", "true")
	w := newKeepaliveTestWorker(t, "conv-no-keepalive", "openai", "https://api.openai.com/v1")
	defer w.Evict()

	w.mu.Lock()
	hasStop := w.cacheKeepaliveStop != nil
	w.mu.Unlock()
	if hasStop {
		t.Fatal("expected cache keepalive not to start for non-anthropic provider")
	}
}
