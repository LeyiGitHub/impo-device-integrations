package ls26uplink

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

// Only a separately created ephemeral database is permitted. This test never
// creates schema, deletes rows or reads production configuration.
func TestMySQLUplinkConcurrentClaimAndRestart(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_LS26_UPLINK_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated migrated uplink database")
	}
	cfg, err := mysqldriver.ParseDSN(dsn)
	if err != nil || !strings.HasPrefix(cfg.DBName, "ls26_uplink_test_") {
		t.Fatal("isolated uplink test database required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := OpenMySQL(ctx, dsn)
	if err != nil {
		t.Fatal("test store unavailable")
	}
	defer s.Close()
	r := fixture(time.Now().UTC())
	r.SessionID = "test-" + time.Now().UTC().Format("20060102T150405.000000000")
	r.Key = CanonicalKey(r.Scope, r.SessionID, r.ClientTurnID)
	var claims atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, fresh, e := s.Reserve(ctx, r)
			if e != nil {
				t.Error("concurrent reserve failed")
			}
			if fresh {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatal("reserve did not elect one owner")
	}
	if _, err = s.SetReply(ctx, r.Key, r.Proof, replyFixture()); err != nil {
		t.Fatal("reply persistence failed")
	}
	reopened, err := OpenMySQL(ctx, dsn)
	if err != nil {
		t.Fatal("reopen failed")
	}
	defer reopened.Close()
	claims.Store(0)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, fresh, e := reopened.ClaimOutput(ctx, r.Key, r.Proof, r.LiveProcessID)
			if e != nil {
				t.Error("concurrent claim failed")
			}
			if fresh {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatal("more than one output intent")
	}
	got, fresh, err := s.ClaimOutput(ctx, r.Key, r.Proof, r.LiveProcessID)
	if err != nil || fresh || got.State != StateOutputIntent {
		t.Fatal("output was replayed on another connection")
	}
	if _, err = s.Cancel(ctx, r.Key, r.Proof, "test_cancel"); err != nil {
		t.Fatal("cancel failed")
	}
	if _, err = reopened.SetReply(ctx, r.Key, r.Proof, replyFixture()); !errors.Is(err, ErrTerminal) {
		t.Fatal("cancelled reply resurrected")
	}
	got, fresh, err = reopened.Reserve(ctx, r)
	if err != nil || fresh || got.State != StateCancelled {
		t.Fatal("cancelled owner resurrected")
	}
	got, err = reopened.GetByRun(ctx, r.SessionID, r.RunID)
	if err != nil || got.Key != r.Key || got.State != StateCancelled {
		t.Fatal("original run lookup lost")
	}
}
