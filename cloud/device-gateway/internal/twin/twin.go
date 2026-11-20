package twin

import (
	"encoding/json"
	"sync"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/robot"
)

const (
	defaultMaxRecords       = 4096
	defaultMaxStatusHistory = 64
	defaultOfflineRetention = 24 * time.Hour
)

const (
	StatusOnline         = "online"
	StatusPendingOffline = "pending_offline"
	StatusOffline        = "offline"
)

type Twin struct {
	TenantID         string                 `json:"tenant_id"`
	ProductID        string                 `json:"product_id"`
	DeviceID         string                 `json:"device_id"`
	RobotDeviceID    string                 `json:"robot_device_id"`
	SessionID        string                 `json:"session_id,omitempty"`
	TraceID          string                 `json:"trace_id,omitempty"`
	ConnectionStatus string                 `json:"connection_status"`
	LastSeenAt       time.Time              `json:"last_seen_at,omitempty"`
	ReportedStatus   map[string]any         `json:"reported_status,omitempty"`
	RecentEvents     []robot.EventRecord    `json:"recent_events,omitempty"`
	StatusHistory    []ConnectionTransition `json:"status_history,omitempty"`
}

type ConnectionTransition struct {
	Status    string    `json:"status"`
	SessionID string    `json:"session_id,omitempty"`
	At        time.Time `json:"at"`
}

type Store struct {
	mu               sync.RWMutex
	records          map[string]*Twin
	maxRecords       int
	maxStatusHistory int
	offlineRetention time.Duration
}

func NewStore() *Store {
	return newStoreWithLimits(defaultMaxRecords, defaultMaxStatusHistory, defaultOfflineRetention)
}

func newStoreWithLimits(maxRecords, maxStatusHistory int, offlineRetention time.Duration) *Store {
	return &Store{
		records:          map[string]*Twin{},
		maxRecords:       maxRecords,
		maxStatusHistory: maxStatusHistory,
		offlineRetention: offlineRetention,
	}
}

func (s *Store) MarkOnline(binding config.Binding, sessionID, traceID string, now time.Time) Twin {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	record := s.ensure(binding)
	record.SessionID = sessionID
	record.TraceID = traceID
	record.ConnectionStatus = StatusOnline
	record.LastSeenAt = now
	s.appendStatusLocked(record, ConnectionTransition{Status: StatusOnline, SessionID: sessionID, At: now})
	return clone(*record)
}

func (s *Store) UpdateLastSeen(tenantID, deviceID string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record := s.records[key(tenantID, deviceID)]; record != nil {
		record.LastSeenAt = now
	}
}

func (s *Store) MarkPendingOffline(tenantID, deviceID, sessionID string, now time.Time) {
	s.setStatus(tenantID, deviceID, sessionID, StatusPendingOffline, now)
}

func (s *Store) MarkOffline(tenantID, deviceID, sessionID string, now time.Time) {
	s.setStatus(tenantID, deviceID, sessionID, StatusOffline, now)
}

func (s *Store) ApplyEvent(tenantID, deviceID string, event robot.EventRecord, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.records[key(tenantID, deviceID)]
	if record == nil {
		return
	}
	record.LastSeenAt = now
	record.RecentEvents = append(record.RecentEvents, event)
	if len(record.RecentEvents) > 20 {
		record.RecentEvents = record.RecentEvents[len(record.RecentEvents)-20:]
	}
}

func (s *Store) ApplyStatus(tenantID, deviceID string, reported map[string]any, now time.Time) (Twin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.records[key(tenantID, deviceID)]
	if record == nil {
		return Twin{}, false
	}
	record.LastSeenAt = now
	if record.ReportedStatus == nil {
		record.ReportedStatus = map[string]any{}
	}
	for k, v := range reported {
		record.ReportedStatus[k] = v
	}
	record.ReportedStatus["reported_status_version"] = reportedStatusVersion(record.ReportedStatus["reported_status_version"]) + 1
	record.ReportedStatus["reported_status_updated_at"] = now.UTC().Format(time.RFC3339Nano)
	return clone(*record), true
}

func reportedStatusVersion(value any) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int64:
		return typed
	case uint64:
		return int64(typed)
	case float64:
		return int64(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return parsed
	default:
		return 0
	}
}

func (s *Store) Get(tenantID, deviceID string) (Twin, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record := s.records[key(tenantID, deviceID)]
	if record == nil {
		return Twin{}, false
	}
	return clone(*record), true
}

func (s *Store) setStatus(tenantID, deviceID, sessionID, status string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.records[key(tenantID, deviceID)]
	if record == nil {
		return
	}
	if record.SessionID == sessionID || sessionID == "" {
		record.ConnectionStatus = status
		record.LastSeenAt = now
		s.appendStatusLocked(record, ConnectionTransition{Status: status, SessionID: sessionID, At: now})
		if status == StatusOffline {
			record.SessionID = ""
		}
	}
}

func (s *Store) ensure(binding config.Binding) *Twin {
	k := key(binding.TenantID, binding.DeviceID)
	record := s.records[k]
	if record == nil {
		for s.maxRecords > 0 && len(s.records) >= s.maxRecords {
			if !s.evictOldestOfflineLocked() {
				break
			}
		}
		record = &Twin{
			TenantID:         binding.TenantID,
			ProductID:        binding.ProductID,
			DeviceID:         binding.DeviceID,
			RobotDeviceID:    binding.RobotDeviceID,
			ConnectionStatus: StatusOffline,
			ReportedStatus:   map[string]any{},
		}
		s.records[k] = record
	}
	return record
}

func (s *Store) appendStatusLocked(record *Twin, transition ConnectionTransition) {
	record.StatusHistory = append(record.StatusHistory, transition)
	if s.maxStatusHistory > 0 && len(record.StatusHistory) > s.maxStatusHistory {
		record.StatusHistory = append([]ConnectionTransition(nil), record.StatusHistory[len(record.StatusHistory)-s.maxStatusHistory:]...)
	}
}

func (s *Store) pruneLocked(now time.Time) {
	if s.offlineRetention > 0 {
		for key, record := range s.records {
			if record.ConnectionStatus == StatusOffline && !record.LastSeenAt.IsZero() && now.Sub(record.LastSeenAt) >= s.offlineRetention {
				delete(s.records, key)
			}
		}
	}
	for s.maxRecords > 0 && len(s.records) > s.maxRecords {
		if !s.evictOldestOfflineLocked() {
			return
		}
	}
}

func (s *Store) evictOldestOfflineLocked() bool {
	oldestKey := ""
	var oldest time.Time
	for key, record := range s.records {
		if record.ConnectionStatus != StatusOffline {
			continue
		}
		if oldestKey == "" || record.LastSeenAt.Before(oldest) {
			oldestKey = key
			oldest = record.LastSeenAt
		}
	}
	if oldestKey == "" {
		return false
	}
	delete(s.records, oldestKey)
	return true
}

func key(tenantID, deviceID string) string {
	return tenantID + "/" + deviceID
}

func clone[T any](in T) T {
	raw, _ := json.Marshal(in)
	var out T
	_ = json.Unmarshal(raw, &out)
	return out
}
