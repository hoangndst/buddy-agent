package provider

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestStartCacheKeepalive_GatedByEnv(t *testing.T) {
	t.Setenv("BUDDY_CACHE_KEEPALIVE", "")
	var calls atomic.Int32
	stop := StartCacheKeepalive(t.Context(), 10*time.Millisecond, func(context.Context) error {
		calls.Add(1)
		return nil
	})
	time.Sleep(40 * time.Millisecond)
	stop()
	if calls.Load() != 0 {
		t.Fatalf("expected 0 keepalive calls when env unset, got %d", calls.Load())
	}
}

func TestStartCacheKeepalive_PingsAndStops(t *testing.T) {
	t.Setenv("BUDDY_CACHE_KEEPALIVE", "true")
	var calls atomic.Int32
	stop := StartCacheKeepalive(t.Context(), 15*time.Millisecond, func(context.Context) error {
		calls.Add(1)
		return nil
	})

	deadline := time.Now().Add(500 * time.Millisecond)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	stop() // idempotent

	got := calls.Load()
	if got < 2 {
		t.Fatalf("expected at least 2 keepalive pings, got %d", got)
	}
	time.Sleep(40 * time.Millisecond)
	if calls.Load() != got {
		t.Fatalf("expected pings to stop after stop(), before=%d after=%d", got, calls.Load())
	}
}
