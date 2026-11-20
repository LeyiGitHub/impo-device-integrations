package twin

import (
	"fmt"
	"testing"
	"time"

	"device-gateway/internal/config"
)

func TestStoreBoundsStatusHistory(t *testing.T) {
	store := newStoreWithLimits(8, 3, time.Hour)
	binding := config.Binding{TenantID: "tenant", ProductID: "product", DeviceID: "device", RobotDeviceID: "robot"}
	base := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	for index := 0; index < 3; index++ {
		sessionID := fmt.Sprintf("session-%d", index)
		store.MarkOnline(binding, sessionID, "trace", base.Add(time.Duration(index)*time.Second))
		store.MarkOffline(binding.TenantID, binding.DeviceID, sessionID, base.Add(time.Duration(index)*time.Second+time.Millisecond))
	}
	record, ok := store.Get(binding.TenantID, binding.DeviceID)
	if !ok {
		t.Fatal("twin record missing")
	}
	if got := len(record.StatusHistory); got != 3 {
		t.Fatalf("status history length = %d, want 3", got)
	}
}

func TestStorePrunesExpiredOfflineRecords(t *testing.T) {
	store := newStoreWithLimits(8, 3, time.Minute)
	base := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	old := config.Binding{TenantID: "tenant", ProductID: "product", DeviceID: "old", RobotDeviceID: "old"}
	store.MarkOnline(old, "old-session", "trace", base)
	store.MarkOffline(old.TenantID, old.DeviceID, "old-session", base)
	current := config.Binding{TenantID: "tenant", ProductID: "product", DeviceID: "current", RobotDeviceID: "current"}
	store.MarkOnline(current, "current-session", "trace", base.Add(2*time.Minute))

	if _, ok := store.Get(old.TenantID, old.DeviceID); ok {
		t.Fatal("expired offline twin was not pruned")
	}
}

func TestStoreApplyStatusTracksReportedStatusVersionAndUpdatedAt(t *testing.T) {
	store := NewStore()
	binding := config.Binding{TenantID: "tenant", ProductID: "product", DeviceID: "device", RobotDeviceID: "robot"}
	firstAt := time.Date(2026, 7, 22, 1, 2, 3, 456000000, time.UTC)
	store.MarkOnline(binding, "session", "trace", firstAt.Add(-time.Second))

	first, applied := store.ApplyStatus(binding.TenantID, binding.DeviceID, map[string]any{"volume": 30}, firstAt)
	if !applied {
		t.Fatal("first status update was not applied")
	}
	if got := reportedStatusVersion(first.ReportedStatus["reported_status_version"]); got != 1 {
		t.Fatalf("first reported_status_version = %d, want 1", got)
	}
	if got := first.ReportedStatus["reported_status_updated_at"]; got != firstAt.Format(time.RFC3339Nano) {
		t.Fatalf("first reported_status_updated_at = %#v, want %q", got, firstAt.Format(time.RFC3339Nano))
	}

	secondAt := firstAt.Add(250 * time.Millisecond)
	second, applied := store.ApplyStatus(binding.TenantID, binding.DeviceID, map[string]any{"volume": 45}, secondAt)
	if !applied {
		t.Fatal("second status update was not applied")
	}
	if got := reportedStatusVersion(second.ReportedStatus["reported_status_version"]); got != 2 {
		t.Fatalf("second reported_status_version = %d, want 2", got)
	}
	if got := second.ReportedStatus["reported_status_updated_at"]; got != secondAt.Format(time.RFC3339Nano) {
		t.Fatalf("second reported_status_updated_at = %#v, want %q", got, secondAt.Format(time.RFC3339Nano))
	}
	if got := second.ReportedStatus["volume"]; got != float64(45) {
		t.Fatalf("second reported volume = %#v, want 45", got)
	}
}
