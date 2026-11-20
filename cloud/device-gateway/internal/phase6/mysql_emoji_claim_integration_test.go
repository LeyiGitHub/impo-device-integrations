package phase6

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMySQLEmojiClaimRecoveryConcurrencyAndIsolation(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	claim, _ := emojiClaimFixture(t)
	claim.RunID = fmt.Sprintf("emoji-test-%d", time.Now().UnixNano())
	claim.SessionID = claim.RunID
	if err = store.SetConnectionEpoch(ctx, claim.SessionID, claim.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	var count atomic.Int32
	var wg sync.WaitGroup
	var winner EmojiClaim
	var mu sync.Mutex
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := claim
			v.Marker.MarkerID = fmt.Sprint(i)
			admitted, err := store.ClaimEmoji(ctx, v)
			if err != nil {
				t.Error(err)
			}
			if admitted {
				count.Add(1)
				mu.Lock()
				winner = v
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("non-atomic budget", count.Load())
	}
	reopened, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if ok, err := reopened.ClaimEmoji(ctx, winner); err != nil || !ok {
		t.Fatal("reopen", ok, err)
	}
	for _, change := range []func(*EmojiClaim){func(c *EmojiClaim) { c.Generation++ }, func(c *EmojiClaim) { c.AudioEpoch++ }, func(c *EmojiClaim) { c.Marker.ValidUntilUnixMS++ }, func(c *EmojiClaim) { c.TextSHA256 = stableHash("changed") }} {
		next := winner
		change(&next)
		if _, err := reopened.ClaimEmoji(ctx, next); !errors.Is(err, ErrSentenceBindingConflict) {
			t.Fatal("identity changed", err)
		}
	}
	other := winner
	other.TenantID = "another-tenant"
	if ok, err := reopened.ClaimEmoji(ctx, other); err != nil || !ok {
		t.Fatal("tenant", err)
	}
	next := winner
	next.RunID += "-next"
	if ok, err := reopened.ClaimEmoji(ctx, next); err != nil || !ok {
		t.Fatal("new run", err)
	}
	if err = store.SetConnectionEpoch(ctx, winner.SessionID, winner.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.ClaimEmoji(ctx, winner); !errors.Is(err, ErrStaleConnectionEpoch) {
		t.Fatal("old connection", err)
	}
	winner.ConnectionEpoch++
	if _, err = reopened.ClaimEmoji(ctx, winner); !errors.Is(err, ErrSentenceBindingConflict) {
		t.Fatal("relabel", err)
	}
}
