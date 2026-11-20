package phase6

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

func TestPresentationCadenceIndependentFamiliesAndSemantics(t *testing.T) {
	store := NewMemoryStore()
	claim := PresentationCadenceClaim{Scope: Scope{DeviceID: "toy", SessionID: "session", ConnectionEpoch: 1}, Family: "screen_expression", Semantic: "happy", RepeatWindow: time.Minute}
	if ok, _, err := store.ClaimPresentationCadence(context.Background(), claim); err != nil || !ok {
		t.Fatalf("first: %v %v", ok, err)
	}
	if ok, reason, err := store.ClaimPresentationCadence(context.Background(), claim); err != nil || ok || reason != "presentation_repeat_merged" {
		t.Fatalf("repeat: %v %s %v", ok, reason, err)
	}
	claim.Semantic = "support"
	if ok, _, err := store.ClaimPresentationCadence(context.Background(), claim); err != nil || !ok {
		t.Fatalf("changed meaning: %v %v", ok, err)
	}
	claim.Family = "motion_cue"
	claim.Cooldown = time.Minute
	if ok, _, err := store.ClaimPresentationCadence(context.Background(), claim); err != nil || !ok {
		t.Fatalf("separate modality: %v %v", ok, err)
	}
	claim.Semantic = "attend"
	if ok, reason, err := store.ClaimPresentationCadence(context.Background(), claim); err != nil || ok || reason != "presentation_cooldown" {
		t.Fatalf("motor cooldown: %v %s %v", ok, reason, err)
	}
}

func TestMySQLPresentationCadenceConcurrentClaimsAndReopen(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated real MySQL required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	suffix := fmt.Sprint(time.Now().UnixNano())
	claim := PresentationCadenceClaim{Scope: Scope{DeviceID: "cadence-toy-" + suffix, SessionID: "cadence-session-" + suffix, ConnectionEpoch: 1}, Family: "screen_expression", Semantic: "happy", RepeatWindow: time.Minute}
	if err := first.SetConnectionEpoch(ctx, claim.Scope.SessionID, 1); err != nil {
		t.Fatal(err)
	}
	results := make(chan bool, 12)
	failures := make(chan error, 12)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			store := first
			if i%2 == 1 {
				store = second
			}
			ok, _, err := store.ClaimPresentationCadence(ctx, claim)
			results <- ok
			failures <- err
		}(i)
	}
	wg.Wait()
	close(results)
	close(failures)
	winners := 0
	for ok := range results {
		if ok {
			winners++
		}
	}
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("atomic winners=%d, want 1", winners)
	}
	reopened, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if ok, reason, err := reopened.ClaimPresentationCadence(ctx, claim); err != nil || ok || reason != "presentation_repeat_merged" {
		t.Fatalf("reopen: %v %s %v", ok, reason, err)
	}
	// Advance only this test fixture's stored window; no sleep or production row.
	key := stableHash(claim.Scope.DeviceID + "\x00" + claim.Family)
	if _, err := reopened.db.ExecContext(ctx, `UPDATE device_gateway_presentation_cadence SET repeat_until_ms=0 WHERE cadence_key=?`, key); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := reopened.ClaimPresentationCadence(ctx, claim); err != nil || !ok {
		t.Fatalf("expired repeat window: %v %v", ok, err)
	}
	if err := reopened.SetConnectionEpoch(ctx, claim.Scope.SessionID, 2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reopened.ClaimPresentationCadence(ctx, claim); !errors.Is(err, ErrStaleConnectionEpoch) {
		t.Fatalf("old connection admitted: %v", err)
	}
}
