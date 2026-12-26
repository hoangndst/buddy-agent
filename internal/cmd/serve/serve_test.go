package serve

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/gateway"
)

type fakeBackend struct {
	mu            sync.Mutex
	conversations []ConversationItem
	cronStatus    *protocol.CronStatusResult
	events        []SSEEvent
}

func (f *fakeBackend) ListConversations(_ context.Context, _ string, _ int) ([]ConversationItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ConversationItem, len(f.conversations))
	copy(out, f.conversations)
	return out, nil
}

func (f *fakeBackend) StartConversation(_ context.Context, req CreateConversationRequest) (ConversationItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	item := ConversationItem{
		ID:    "conv-new",
		Task:  req.Prompt,
		State: "running",
	}
	f.conversations = append(f.conversations, item)
	return item, nil
}

func (f *fakeBackend) SubmitMessageStream(_ context.Context, _ string, _ SubmitMessageRequest, emit func(SSEEvent) error) error {
	f.mu.Lock()
	evs := make([]SSEEvent, len(f.events))
	copy(evs, f.events)
	f.mu.Unlock()
	for _, ev := range evs {
		if err := emit(ev); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeBackend) CronStatus(_ context.Context) (*protocol.CronStatusResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cronStatus, nil
}

func TestResolveAuthTokenAndLoopbackGuard(t *testing.T) {
	if !IsLoopbackAddr("127.0.0.1:7337") || !IsLoopbackAddr("localhost:7337") || !IsLoopbackAddr("[::1]:7337") {
		t.Fatal("expected loopback addresses to be recognized")
	}
	if IsLoopbackAddr("0.0.0.0:7337") || IsLoopbackAddr("192.168.1.10:7337") {
		t.Fatal("expected non-loopback addresses to be rejected")
	}

	// Non-loopback without explicit token must fail.
	if _, _, err := ResolveAuthToken("0.0.0.0:7337", ""); err == nil {
		t.Fatal("expected error when binding non-loopback without --token")
	}

	// Loopback without token auto-generates 32-byte hex (64 chars).
	tok, generated, err := ResolveAuthToken("127.0.0.1:7337", "")
	if err != nil {
		t.Fatalf("ResolveAuthToken loopback: %v", err)
	}
	if !generated || len(tok) != 64 {
		t.Fatalf("expected generated 64-char hex token, got generated=%v len=%d", generated, len(tok))
	}

	// Explicit token passes even on non-loopback.
	tok2, generated2, err := ResolveAuthToken("0.0.0.0:7337", "my-secret")
	if err != nil {
		t.Fatalf("ResolveAuthToken explicit: %v", err)
	}
	if generated2 || tok2 != "my-secret" {
		t.Fatalf("unexpected explicit token result: %q generated=%v", tok2, generated2)
	}
}

func TestServeHandlerAuthAndEndpoints(t *testing.T) {
	const token = "super-secret-token"
	backend := &fakeBackend{
		conversations: []ConversationItem{
			{ID: "conv-1", Task: "existing", State: "idle"},
		},
		cronStatus: &protocol.CronStatusResult{
			Jobs: []protocol.CronJobStatusEntry{
				{JobID: "j1", Name: "daily", Status: "completed"},
			},
		},
		events: []SSEEvent{
			{ID: 1, Event: "text_delta", Data: map[string]string{"delta": "hello "}},
			{ID: 2, Event: "text_delta", Data: map[string]string{"delta": "world"}},
			{ID: 3, Event: "finished", Data: map[string]string{"status": "done"}},
		},
	}

	ts := httptest.NewServer(NewHandler(backend, token))
	defer ts.Close()

	// GET /health is open.
	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status = %d", resp.StatusCode)
	}

	// Unauthenticated /v1/conversations rejected with 401.
	resp, err = http.Get(ts.URL + "/v1/conversations")
	if err != nil {
		t.Fatalf("unauth GET /v1/conversations: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// Wrong token rejected with 401.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/conversations", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bad token GET /v1/conversations: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", resp.StatusCode)
	}

	// Authorized GET /v1/conversations.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/conversations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/conversations: %v", err)
	}
	var listRes struct {
		Conversations []ConversationItem `json:"conversations"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listRes)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(listRes.Conversations) != 1 {
		t.Fatalf("unexpected list response: status=%d len=%d", resp.StatusCode, len(listRes.Conversations))
	}

	// Authorized POST /v1/conversations.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/conversations", bytes.NewBufferString(`{"prompt":"fix bug"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/conversations: %v", err)
	}
	var created ConversationItem
	_ = json.NewDecoder(resp.Body).Decode(&created)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || created.ID != "conv-new" {
		t.Fatalf("unexpected create response: status=%d item=%+v", resp.StatusCode, created)
	}

	// Authorized POST /v1/conversations/{id}/messages SSE stream.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/conversations/conv-new/messages", bytes.NewBufferString(`{"prompt":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/conversations/{id}/messages: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	var eventNames []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if after, ok := strings.CutPrefix(line, "event: "); ok {
			eventNames = append(eventNames, after)
		}
	}
	if len(eventNames) != 3 || eventNames[0] != "text_delta" || eventNames[2] != "finished" {
		t.Fatalf("unexpected SSE events: %v", eventNames)
	}

	// Authorized GET /v1/cron/status.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/cron/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/cron/status: %v", err)
	}
	var cronRes protocol.CronStatusResult
	_ = json.NewDecoder(resp.Body).Decode(&cronRes)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(cronRes.Jobs) != 1 || cronRes.Jobs[0].JobID != "j1" {
		t.Fatalf("unexpected cron status: status=%d res=%+v", resp.StatusCode, cronRes)
	}

	// Oversized request body (> 2 MiB) rejected with 413.
	big := bytes.Repeat([]byte("a"), MaxRequestBodyBytes+10)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/conversations", bytes.NewReader(big))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("oversized POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d", resp.StatusCode)
	}
}

func TestServeGatewayWebhooks(t *testing.T) {
	home := t.TempDir()
	pairingPath := filepath.Join(home, ".buddy", "gateway-pairing.json")

	// Mock Telegram sendMessage API.
	var mu sync.Mutex
	var sentTexts []string
	tgAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		sentTexts = append(sentTexts, body.Text)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer tgAPI.Close()

	store, err := gateway.NewPairingStore(pairingPath)
	if err != nil {
		t.Fatalf("NewPairingStore: %v", err)
	}
	backend := &fakeBackend{
		events: []SSEEvent{
			{ID: 1, Event: "text_delta", Data: map[string]string{"delta": "all set"}},
			{ID: 2, Event: "finished", Data: map[string]string{"status": "done"}},
		},
	}
	tgAdapter := gateway.NewTelegramAdapter("bot-tok",
		gateway.WithTelegramSecretToken("tg-secret"),
		gateway.WithTelegramAPIBase(tgAPI.URL),
	)
	router := gateway.NewRouter(store, NewGatewayPromptRunner(backend), tgAdapter)
	ts := httptest.NewServer(NewHandlerWithGateway(backend, "api-token", router))
	defer ts.Close()

	update := `{"update_id":1,"message":{"message_id":10,"from":{"id":42},"chat":{"id":99},"text":"hello buddy"}}`

	// Invalid secret rejected with 401.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhooks/telegram", strings.NewReader(update))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "wrong")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bad secret webhook: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad secret, got %d", resp.StatusCode)
	}

	// Unpaired sender gets pairing prompt reply.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/webhooks/telegram", strings.NewReader(update))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-secret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unpaired webhook: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for unpaired webhook, got %d", resp.StatusCode)
	}
	pending := store.ListPending()
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending pairing, got %d", len(pending))
	}

	// Approve sender and send two messages (StartConversation then SubmitMessageStream).
	if _, err := store.ApproveCode(pending[0].Code); err != nil {
		t.Fatalf("ApproveCode: %v", err)
	}
	for i := 0; i < 2; i++ {
		req, _ = http.NewRequest(http.MethodPost, ts.URL+"/webhooks/telegram", strings.NewReader(update))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-secret")
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("approved webhook %d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for approved webhook %d, got %d", i, resp.StatusCode)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sentTexts) != 3 {
		t.Fatalf("expected 3 replies (pairing, start, submit), got %d: %v", len(sentTexts), sentTexts)
	}
	if !strings.Contains(sentTexts[0], "Pairing required") {
		t.Fatalf("expected pairing reply, got %q", sentTexts[0])
	}
	if !strings.Contains(sentTexts[1], "conv-new") {
		t.Fatalf("expected started conversation reply, got %q", sentTexts[1])
	}
	if sentTexts[2] != "all set" {
		t.Fatalf("expected streamed reply 'all set', got %q", sentTexts[2])
	}

	// Unconfigured platform returns 404.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/webhooks/discord", strings.NewReader(`{}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("discord webhook: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unconfigured discord webhook, got %d", resp.StatusCode)
	}
}

func TestNewGatewayRouterFromEnvEmpty(t *testing.T) {
	t.Setenv("BUDDY_TELEGRAM_BOT_TOKEN", "")
	t.Setenv("BUDDY_DISCORD_BOT_TOKEN", "")
	t.Setenv("BUDDY_SLACK_BOT_TOKEN", "")
	t.Setenv("BUDDY_SLACK_SIGNING_SECRET", "")

	router, err := NewGatewayRouterFromEnv(&fakeBackend{}, filepath.Join(t.TempDir(), "pairing.json"))
	if err != nil {
		t.Fatalf("NewGatewayRouterFromEnv: %v", err)
	}
	if router != nil {
		t.Fatal("expected nil router when no gateway env vars are set")
	}
}
