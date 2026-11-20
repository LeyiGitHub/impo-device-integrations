package attention

import (
	"context"
	"encoding/binary"
	"os"
	"testing"
	"time"
)

// Explicit opt-in only: never consumes quota in routine CI.
func TestSAACloudAudio(t *testing.T) {
	path, key := os.Getenv("SAA_TEST_WAV"), os.Getenv("SAA_API_KEY")
	if path == "" || key == "" {
		t.Skip("set SAA_TEST_WAV and SAA_API_KEY for live test")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pcm []byte
	for i := 12; i+8 <= len(b); {
		n := int(binary.LittleEndian.Uint32(b[i+4 : i+8]))
		if n < 0 || i+8+n > len(b) {
			t.Fatal("invalid wave")
		}
		if string(b[i:i+4]) == "data" {
			pcm = b[i+8 : i+8+n]
			break
		}
		i += 8 + n + n%2
	}
	if len(pcm) < 32000 {
		t.Fatal("test needs non-empty 16k mono PCM16 wave")
	}
	m := New(Config{Broker: "https://broker.attentionlabs.ai", Token: key, Threshold: .7})
	defer m.Close()
	k := Key{"synthetic-test", "cloud-probe", "pcm"}
	s := m.Open(context.Background(), k)
	audio := append(make([]byte, 16*32000), pcm...)
	audio = append(audio, make([]byte, 5*32000)...)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for i := 0; i < len(audio); i += 3200 {
		<-ticker.C
		s.Feed(audio[i:min(i+3200, len(audio))])
	}
	e := m.Snapshot(k, 16000, 16000+int64(len(pcm))/32)
	t.Logf("speech evidence: %+v", e)
	if e.Reason != "SAA_OK" {
		t.Fatalf("no live speech classification: %+v", e)
	}
}
