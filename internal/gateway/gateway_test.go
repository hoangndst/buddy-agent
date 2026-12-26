package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPairingStoreLifecycleAndPermissions(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "gateway-pairing.json")

	store, err := NewPairingStore(path, WithPairingClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("NewPairingStore: %v", err)
	}

	if store.IsApproved("telegram", "12345") {
		t.Fatal("expected unknown sender to be unapproved")
	}

	code, err := store.IssueCode("Telegram", "12345")
	if err != nil {
		t.Fatalf("IssueCode: %v", err)
	}
	if len(code) != 6 {
		t.Fatalf("expected 6-digit code, got %q", code)
	}

	// File must be written with 0600 permissions.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat pairing store: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 perms, got %o", perm)
	}

	// Issuing again before expiry returns the same code.
	code2, err := store.IssueCode("telegram", "12345")
	if err != nil {
		t.Fatalf("IssueCode repeat: %v", err)
	}
	if code2 != code {
		t.Fatalf("expected stable pending code %q, got %q", code, code2)
	}

	// Wrong code rejected.
	if _, err := store.ApproveCode("000000"); !errors.Is(err, ErrInvalidOrExpiredCode) && code != "000000" {
		t.Fatalf("expected ErrInvalidOrExpiredCode, got %v", err)
	}

	// Valid code approves.
	approved, err := store.ApproveCode(code)
	if err != nil {
		t.Fatalf("ApproveCode: %v", err)
	}
	if approved.Platform != "telegram" || approved.SenderID != "12345" {
		t.Fatalf("unexpected approved sender: %+v", approved)
	}
	if !store.IsApproved("telegram", "12345") {
		t.Fatal("expected sender to be approved after ApproveCode")
	}

	// Reload from disk verifies persistence.
	reloaded, err := NewPairingStore(path, WithPairingClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("reload PairingStore: %v", err)
	}
	if !reloaded.IsApproved("telegram", "12345") {
		t.Fatal("expected approved sender to survive reload")
	}

	// Revoke removes approval.
	if err := reloaded.Revoke("telegram", "12345"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if reloaded.IsApproved("telegram", "12345") {
		t.Fatal("expected sender to be unapproved after Revoke")
	}
}

func TestPairingStoreExpiration(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	path := filepath.Join(t.TempDir(), "gateway-pairing.json")

	store, err := NewPairingStore(path, WithPairingClock(clock), WithPairingTTL(10*time.Minute))
	if err != nil {
		t.Fatalf("NewPairingStore: %v", err)
	}
	code, err := store.IssueCode("slack", "U999")
	if err != nil {
		t.Fatalf("IssueCode: %v", err)
	}

	mu.Lock()
	now = now.Add(11 * time.Minute)
	mu.Unlock()

	if _, err := store.ApproveCode(code); !errors.Is(err, ErrInvalidOrExpiredCode) {
		t.Fatalf("expected expired code error, got %v", err)
	}
}

func TestVerifySlackSignature(t *testing.T) {
	secret := "slack-signing-secret"
	now := time.Unix(1700000000, 0)
	ts := fmt.Sprintf("%d", now.Unix())
	body := []byte(`{"type":"event_callback","event":{"type":"message","user":"U1","channel":"C1","text":"hi","ts":"123.456"}}`)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + ts + ":"))
	mac.Write(body)
	validSig := "v0=" + hex.EncodeToString(mac.Sum(nil))

	if !VerifySlackSignature(secret, ts, validSig, body, now) {
		t.Fatal("expected valid Slack signature to pass")
	}
	if VerifySlackSignature(secret, ts, validSig+"x", body, now) {
		t.Fatal("expected tampered signature to fail")
	}
	if VerifySlackSignature(secret, ts, validSig, []byte(`{"tampered":true}`), now) {
		t.Fatal("expected tampered body to fail")
	}
	if VerifySlackSignature(secret, ts, validSig, body, now.Add(6*time.Minute)) {
		t.Fatal("expected stale timestamp outside replay window to fail")
	}
}

func TestRouterAndAdaptersEndToEnd(t *testing.T) {
	var sentMu sync.Mutex
	var telegramSent, discordSent, slackSent []string

	tgAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sentMu.Lock()
		telegramSent = append(telegramSent, fmt.Sprint(body["text"]))
		sentMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgAPI.Close()

	dcAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sentMu.Lock()
		discordSent = append(discordSent, fmt.Sprint(body["content"]))
		sentMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"1"}`))
	}))
	defer dcAPI.Close()

	slAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sentMu.Lock()
		slackSent = append(slackSent, fmt.Sprint(body["text"]))
		sentMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer slAPI.Close()

	now := time.Now().UTC()
	store, err := NewPairingStore(filepath.Join(t.TempDir(), "pairing.json"), WithPairingClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("NewPairingStore: %v", err)
	}

	tgAdapter := NewTelegramAdapter("tg-token",
		WithTelegramSecretToken("tg-secret"),
		WithTelegramAPIBase(tgAPI.URL),
	)
	dcAdapter := NewDiscordAdapter("dc-token", WithDiscordAPIBase(dcAPI.URL))
	slAdapter := NewSlackAdapter("sl-token", "sl-secret",
		WithSlackAPIBase(slAPI.URL),
		WithSlackClock(func() time.Time { return now }),
	)

	var runnerCalls int
	router := NewRouter(store, func(_ context.Context, msg InboundMessage) (string, error) {
		runnerCalls++
		return "echo:" + msg.Text, nil
	}, tgAdapter, dcAdapter, slAdapter)

	// 1. Telegram unknown sender gets pairing prompt, runner NOT called.
	tgReq := httptest.NewRequest(http.MethodPost, "/webhooks/telegram", bytes.NewBufferString(`{
		"update_id": 1,
		"message": {"message_id": 7, "from": {"id": 42}, "chat": {"id": 99}, "text": "hello"}
	}`))
	tgReq.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-secret")
	tgRec := httptest.NewRecorder()
	router.WebhookHandler("telegram").ServeHTTP(tgRec, tgReq)
	if tgRec.Code != http.StatusOK {
		t.Fatalf("telegram webhook status = %d, body = %s", tgRec.Code, tgRec.Body.String())
	}
	if runnerCalls != 0 {
		t.Fatalf("expected runner not to run for unapproved sender, got %d", runnerCalls)
	}

	// Bad secret rejected with 401.
	badTg := httptest.NewRequest(http.MethodPost, "/webhooks/telegram", bytes.NewBufferString(`{}`))
	badTg.Header.Set("X-Telegram-Bot-Api-Secret-Token", "wrong")
	badRec := httptest.NewRecorder()
	router.WebhookHandler("telegram").ServeHTTP(badRec, badTg)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad telegram secret, got %d", badRec.Code)
	}

	// Approve the issued code and retry.
	pending := store.ListPending()
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending pairing, got %d", len(pending))
	}
	if _, err := store.ApproveCode(pending[0].Code); err != nil {
		t.Fatalf("ApproveCode: %v", err)
	}
	tgReq2 := httptest.NewRequest(http.MethodPost, "/webhooks/telegram", bytes.NewBufferString(`{
		"update_id": 2,
		"message": {"message_id": 8, "from": {"id": 42}, "chat": {"id": 99}, "text": "status?"}
	}`))
	tgReq2.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-secret")
	tgRec2 := httptest.NewRecorder()
	router.WebhookHandler("telegram").ServeHTTP(tgRec2, tgReq2)
	if tgRec2.Code != http.StatusOK {
		t.Fatalf("telegram approved webhook status = %d", tgRec2.Code)
	}
	if runnerCalls != 1 {
		t.Fatalf("expected runner to be called once, got %d", runnerCalls)
	}

	// 2. Discord webhook triggers pairing challenge.
	dcReq := httptest.NewRequest(http.MethodPost, "/webhooks/discord", bytes.NewBufferString(`{
		"id": "m1", "channel_id": "ch1", "author": {"id": "u1"}, "content": "ping"
	}`))
	dcRec := httptest.NewRecorder()
	router.WebhookHandler("discord").ServeHTTP(dcRec, dcReq)
	if dcRec.Code != http.StatusOK {
		t.Fatalf("discord webhook status = %d", dcRec.Code)
	}

	// 3. Slack webhook verifies HMAC signature.
	slBody := []byte(`{"type":"event_callback","event":{"type":"app_mention","user":"U77","channel":"C77","text":"hi","ts":"1.2"}}`)
	ts := fmt.Sprintf("%d", now.Unix())
	mac := hmac.New(sha256.New, []byte("sl-secret"))
	mac.Write([]byte("v0:" + ts + ":"))
	mac.Write(slBody)
	sig := "v0=" + hex.EncodeToString(mac.Sum(nil))

	badSl := httptest.NewRequest(http.MethodPost, "/webhooks/slack", bytes.NewReader(slBody))
	badSl.Header.Set(slackHeaderTimestamp, ts)
	badSl.Header.Set(slackHeaderSignature, "v0=deadbeef")
	badSlRec := httptest.NewRecorder()
	router.WebhookHandler("slack").ServeHTTP(badSlRec, badSl)
	if badSlRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad slack signature, got %d", badSlRec.Code)
	}

	slReq := httptest.NewRequest(http.MethodPost, "/webhooks/slack", bytes.NewReader(slBody))
	slReq.Header.Set(slackHeaderTimestamp, ts)
	slReq.Header.Set(slackHeaderSignature, sig)
	slRec := httptest.NewRecorder()
	router.WebhookHandler("slack").ServeHTTP(slRec, slReq)
	if slRec.Code != http.StatusOK {
		t.Fatalf("slack webhook status = %d, body = %s", slRec.Code, slRec.Body.String())
	}

	// 4. SendCronDigest delivers formatted digest.
	err = router.SendCronDigest(context.Background(), "telegram", "99", []CronDigestEntry{
		{JobID: "j1", Name: "nightly-tests", Status: "completed", Summary: "all green"},
	})
	if err != nil {
		t.Fatalf("SendCronDigest: %v", err)
	}

	sentMu.Lock()
	defer sentMu.Unlock()
	if len(telegramSent) != 3 {
		t.Fatalf("expected 3 telegram sends, got %d: %v", len(telegramSent), telegramSent)
	}
	if !strings.Contains(telegramSent[0], pending[0].Code) {
		t.Fatalf("expected pairing code in first telegram send, got %q", telegramSent[0])
	}
	if telegramSent[1] != "echo:status?" {
		t.Fatalf("expected echo reply, got %q", telegramSent[1])
	}
	if !strings.Contains(telegramSent[2], "Cron Digest") || !strings.Contains(telegramSent[2], "nightly-tests") {
		t.Fatalf("unexpected cron digest: %q", telegramSent[2])
	}
	if len(discordSent) != 1 || !strings.Contains(discordSent[0], "Pairing required") {
		t.Fatalf("unexpected discord sends: %v", discordSent)
	}
	if len(slackSent) != 1 || !strings.Contains(slackSent[0], "Pairing required") {
		t.Fatalf("unexpected slack sends: %v", slackSent)
	}
}
