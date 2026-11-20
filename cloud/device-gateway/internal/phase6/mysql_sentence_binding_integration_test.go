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

// Use an isolated disposable schema. This test deliberately migrates and writes
// it; it never reads application credentials or defaults to a development DB.
func TestMySQLSentenceBindingReopenConflictAndTenantIsolation(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r, i, e := sentenceBindingFixture(t)
	r.Scope.SessionID += "-" + fmt.Sprint(time.Now().UnixNano())
	b, err := NewSentenceAudioBinding(r, i, e)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetConnectionEpoch(ctx, b.SessionID, b.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	if _, duplicate, err := store.FreezeSentenceBinding(ctx, b); err != nil || duplicate {
		t.Fatalf("first: %v %v", duplicate, err)
	}
	reopened, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if saved, duplicate, err := reopened.FreezeSentenceBinding(ctx, b); err != nil || !duplicate || saved != b {
		t.Fatalf("reopen: %+v %v %v", saved, duplicate, err)
	}
	var wg sync.WaitGroup
	for n := 0; n < 12; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, duplicate, err := reopened.FreezeSentenceBinding(ctx, b); err != nil || !duplicate {
				t.Errorf("concurrent duplicate: %v %v", duplicate, err)
			}
		}()
	}
	wg.Wait()
	changed := b
	changed.Expression.ValidUntilUnixMS++
	if _, _, err := reopened.FreezeSentenceBinding(ctx, changed); !errors.Is(err, ErrSentenceBindingConflict) {
		t.Fatalf("expiry was renewed: %v", err)
	}
	changed = b
	changed.DevicePlaybackGeneration++
	if _, _, err := reopened.FreezeSentenceBinding(ctx, changed); !errors.Is(err, ErrSentenceBindingConflict) {
		t.Fatalf("generation was relabelled: %v", err)
	}
	r.Scope.TenantID = "tenant-2"
	other, err := NewSentenceAudioBinding(r, i, e)
	if err != nil {
		t.Fatal(err)
	}
	if _, duplicate, err := reopened.FreezeSentenceBinding(ctx, other); err != nil || duplicate {
		t.Fatalf("tenant isolation: %v %v", duplicate, err)
	}
	if err := store.SetConnectionEpoch(ctx, b.SessionID, b.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reopened.FreezeSentenceBinding(ctx, b); !errors.Is(err, ErrStaleConnectionEpoch) {
		t.Fatalf("stale connection accepted: %v", err)
	}
	changed = b
	changed.ConnectionEpoch++
	if _, _, err := reopened.FreezeSentenceBinding(ctx, changed); !errors.Is(err, ErrSentenceBindingConflict) {
		t.Fatalf("new connection relabelled old audio: %v", err)
	}
}
