package httpapi

import (
	"testing"
	"time"
)

func TestTTSStoreEvictsExpiredAndOldestObjects(t *testing.T) {
	base := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	store := newTTSStoreWithLimits(time.Minute, 2, 6)
	store.now = func() time.Time { return base.Add(30 * time.Second) }
	store.Put("one", "audio/wav", []byte("111"), base)
	store.Put("two", "audio/wav", []byte("222"), base.Add(time.Second))
	store.Put("three", "audio/wav", []byte("333"), base.Add(2*time.Second))

	if _, ok := store.Get("one"); ok {
		t.Fatal("oldest TTS object was not evicted")
	}
	if _, ok := store.Get("three"); !ok {
		t.Fatal("newest TTS object was evicted")
	}
	store.now = func() time.Time { return base.Add(2 * time.Minute) }
	if _, ok := store.Get("three"); ok {
		t.Fatal("expired TTS object was not evicted")
	}
}

func TestTTSStreamRejectsUnboundedBuffering(t *testing.T) {
	stream, err := newTTSStream("stream", 16000, 1)
	if err != nil {
		t.Fatal(err)
	}
	stream.bytes = maxTTSStreamBytes - 2
	if stream.Append([]byte{1, 2, 3, 4}) {
		t.Fatal("stream accepted PCM beyond its byte limit")
	}
}
