package ls26control

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

func TestMySQLLS26ReservationSurvivesRestartAndConcurrentClaim(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_LS26_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated migrated LS26 test database")
	}
	parsed, err := mysqldriver.ParseDSN(dsn)
	if err != nil || !strings.Contains(parsed.DBName, "ls26_control_test") {
		t.Fatal("test DSN must name an isolated ls26_control_test database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := OpenMySQL(ctx, dsn)
	if err != nil {
		t.Fatal("test operation store unavailable")
	}
	defer store.Close()
	id := "integration-" + time.Now().UTC().Format("20060102T150405.000000000")
	op := Operation{Request: Request{ActionID: id}, GrantID: "test-grant", Fingerprint: strings.Repeat("a", 64), Status: "unknown", Reason: "dispatch_reserved", DispatchIntentRecorded: true}
	var claims atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, fresh, e := store.Reserve(ctx, op)
			if e != nil {
				t.Error("reservation failed")
			}
			if fresh {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatal("multiple dispatch reservations")
	}
	reopened, err := OpenMySQL(ctx, dsn)
	if err != nil {
		t.Fatal("cannot reopen store")
	}
	defer reopened.Close()
	previous, fresh, err := reopened.Reserve(ctx, op)
	if err != nil || fresh || previous.Status != "unknown" {
		t.Fatal("unfinished intent was replayed after restart")
	}
	op.Fingerprint = strings.Repeat("b", 64)
	previous, fresh, err = reopened.Reserve(ctx, op)
	if err != nil || fresh || previous.Fingerprint == op.Fingerprint {
		t.Fatal("collision overwrote immutable operation")
	}
	volume, yes := 29, true
	previous.ReportedVolume, previous.DeviceReceived, previous.ExecutionCompleted = &volume, &yes, &yes
	previous.Status, previous.CompletionScope, previous.UpdatedAt = "completed", "device_volume_read", time.Now().UTC().Format(time.RFC3339Nano)
	if err := reopened.Finish(ctx, previous); err != nil {
		t.Fatal("cannot persist correlated receipt")
	}
	recorded, err := store.Get(ctx, id)
	if err != nil || recorded.Status != "completed" || recorded.ReportedVolume == nil || *recorded.ReportedVolume != 29 || recorded.ExecutionCompleted == nil || !*recorded.ExecutionCompleted {
		t.Fatal("receipt not visible on independent store connection")
	}
}
