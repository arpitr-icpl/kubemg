package db

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestASharedSignInIsSealedAndTakenOnce(t *testing.T) {
	store, gdb := postgresStore(t)
	withBox(t, secretTestBox(t, 7))
	ctx := context.Background()
	flow := &SSOFlow{StateHash: "h", Source: "192.0.2.1", Payload: "verifier", ExpiresAt: time.Now().Add(time.Minute)}
	if err := store.PutSSOFlow(ctx, flow, 100, 1000); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := gdb.Raw(`SELECT payload FROM sso_flows WHERE state_hash = 'h'`).Scan(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored == "" || strings.Contains(stored, "verifier") {
		t.Fatalf("stored payload = %q, want it sealed", stored)
	}

	var found atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, err := store.TakeSSOFlow(ctx, "h"); err == nil && got != nil && got.Payload == "verifier" {
				found.Add(1)
			}
		})
	}
	wg.Wait()
	if found.Load() != 1 {
		t.Fatalf("%d callbacks found the sign-in, want 1", found.Load())
	}
}

func TestSharedSignInsAreBoundedByDroppingTheOldest(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	live := time.Now().Add(time.Minute)
	put := func(hash, source string, expires time.Time) {
		t.Helper()
		if err := store.PutSSOFlow(ctx, &SSOFlow{StateHash: hash, Source: source, Payload: "p", ExpiresAt: expires}, 2, 4); err != nil {
			t.Fatal(err)
		}
	}
	has := func(hash string) bool {
		var n int64
		gdb.Model(&SSOFlow{}).Where("state_hash = ?", hash).Count(&n)
		return n == 1
	}

	put("late", "z", time.Now().Add(-time.Second))
	if got, err := store.TakeSSOFlow(ctx, "late"); err != nil || got != nil {
		t.Fatalf("an expired sign-in was found: %v, %v", got, err)
	}
	put("other", "b", live)
	put("a1", "a", live)
	put("a2", "a", live)
	put("a3", "a", live)
	if has("late") || has("a1") || !has("a2") || !has("a3") || !has("other") {
		t.Fatal("the address's own oldest sign-in should have gone, and the expired one")
	}
	put("c1", "c", live)
	put("d1", "d", live)
	if has("other") || !has("d1") {
		t.Fatal("past the total, the oldest of all goes")
	}
}
