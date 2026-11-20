package attention

import (
	"context"
	"sync"
	"testing"
	"time"
)

func fixture() (*Manager, Key, *Stream) {
	k := Key{"d", "s", "a"}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Stream{ctx: ctx, cancel: cancel, valid: true, warmed: true, lastUsed: time.Now(), inputMS: 3000, queue: make(chan []byte, 1),
		predictions: []prediction{{0, 500, 2, .9}, {500, 1000, 2, .9}, {1000, 1500, 0, .9}, {1500, 2000, 1, .9}, {2000, 2500, 1, .9}, {2500, 3000, 0, .9}}}
	return &Manager{streams: map[Key]*Stream{k: s}}, k, s
}
func TestSnapshotIsTurnScopedAndSilenceDoesNotOverride(t *testing.T) {
	m, k, s := fixture()
	defer s.Close()
	for _, tc := range []struct {
		start, end int64
		class      int
		reason     string
	}{{0, 1500, 2, "SAA_OK"}, {1500, 3000, 1, "SAA_OK"}, {2500, 3000, 0, "SAA_NO_SPEECH_EVIDENCE"}, {-1, 0, 0, "SAA_AUDIO_RANGE_MISSING"}, {0, 3000, 0, "SAA_INCONCLUSIVE"}} {
		e := m.Snapshot(k, tc.start, tc.end)
		if e.Class != tc.class || e.Reason != tc.reason {
			t.Fatalf("%+v => %+v", tc, e)
		}
	}
	k.SessionID = "other"
	if m.Snapshot(k, 0, 1000).Reason != "SAA_STREAM_MISSING" {
		t.Fatal("cross session leak")
	}
}
func TestWarmupAndDisconnectFailOpenEvidence(t *testing.T) {
	m, k, s := fixture()
	defer s.Close()
	s.warmed = false
	if m.Snapshot(k, 0, 1000).Reason != "SAA_WARMING_UP" {
		t.Fatal("accepted warmup")
	}
	s.warmed = true
	s.valid = false
	if m.Snapshot(k, 0, 1000).Reason != "SAA_STREAM_UNAVAILABLE" {
		t.Fatal("accepted broken stream")
	}
}
func TestQueueOverflowNeverBlocksAndInvalidatesAlignment(t *testing.T) {
	m, k, s := fixture()
	defer s.Close()
	start := time.Now()
	for i := 0; i < 10000; i++ {
		s.Feed(make([]byte, 640))
	}
	if time.Since(start) > time.Second {
		t.Fatal("blocked capture")
	}
	if m.Snapshot(k, 0, 1000).Reason != "SAA_STREAM_UNAVAILABLE" {
		t.Fatal("accepted discontinuous audio")
	}
}
func TestConcurrentSnapshotAndFeed(t *testing.T) {
	m, k, s := fixture()
	defer s.Close()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				s.Feed([]byte{0, 0})
				m.Snapshot(k, 0, 1000)
			}
		}()
	}
	wg.Wait()
}
