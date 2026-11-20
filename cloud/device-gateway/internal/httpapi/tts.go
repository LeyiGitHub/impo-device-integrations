package httpapi

import (
	"sync"
	"time"
)

const (
	defaultTTSObjectTTL      = 5 * time.Minute
	defaultTTSMaxObjects     = 128
	defaultTTSMaxStoredBytes = 64 << 20
)

type ttsObject struct {
	ID          string    `json:"id"`
	ContentType string    `json:"content_type"`
	Data        []byte    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
}

type ttsStore struct {
	mu         sync.RWMutex
	objects    map[string]ttsObject
	totalBytes int
	ttl        time.Duration
	maxObjects int
	maxBytes   int
	now        func() time.Time
}

func newTTSStore() *ttsStore {
	return newTTSStoreWithLimits(defaultTTSObjectTTL, defaultTTSMaxObjects, defaultTTSMaxStoredBytes)
}

func newTTSStoreWithLimits(ttl time.Duration, maxObjects, maxBytes int) *ttsStore {
	return &ttsStore{
		objects:    map[string]ttsObject{},
		ttl:        ttl,
		maxObjects: maxObjects,
		maxBytes:   maxBytes,
		now:        time.Now,
	}
}

func (s *ttsStore) Put(id, contentType string, data []byte, now time.Time) {
	if contentType == "" {
		contentType = "audio/mpeg"
	}
	copyData := append([]byte(nil), data...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredLocked(now)
	if existing, ok := s.objects[id]; ok {
		s.totalBytes -= len(existing.Data)
	}
	s.objects[id] = ttsObject{
		ID:          id,
		ContentType: contentType,
		Data:        copyData,
		CreatedAt:   now,
	}
	s.totalBytes += len(copyData)
	s.enforceLimitsLocked()
}

func (s *ttsStore) Get(id string) (ttsObject, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	object, ok := s.objects[id]
	if !ok {
		return ttsObject{}, false
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	if s.ttl > 0 && now.Sub(object.CreatedAt) >= s.ttl {
		s.deleteLocked(id)
		return ttsObject{}, false
	}
	object.Data = append([]byte(nil), object.Data...)
	return object, true
}

func (s *ttsStore) pruneExpiredLocked(now time.Time) {
	if s.ttl <= 0 {
		return
	}
	for id, object := range s.objects {
		if now.Sub(object.CreatedAt) >= s.ttl {
			s.deleteLocked(id)
		}
	}
}

func (s *ttsStore) enforceLimitsLocked() {
	for (s.maxObjects > 0 && len(s.objects) > s.maxObjects) || (s.maxBytes > 0 && s.totalBytes > s.maxBytes) {
		oldestID := ""
		var oldest time.Time
		for id, object := range s.objects {
			if oldestID == "" || object.CreatedAt.Before(oldest) {
				oldestID = id
				oldest = object.CreatedAt
			}
		}
		if oldestID == "" {
			return
		}
		s.deleteLocked(oldestID)
	}
}

func (s *ttsStore) deleteLocked(id string) {
	if object, ok := s.objects[id]; ok {
		s.totalBytes -= len(object.Data)
		delete(s.objects, id)
	}
}
