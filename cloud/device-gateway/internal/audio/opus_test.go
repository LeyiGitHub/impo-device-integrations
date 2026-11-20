package audio

import (
	"encoding/binary"
	"errors"
	"testing"
)

func TestOpusEncodeDecodeRoundTrip(t *testing.T) {
	const sampleRate = 24000
	pcm := make([]byte, sampleRate*2*60/1000)
	for index := 0; index < len(pcm)/2; index++ {
		sample := int16((index%80 - 40) * 200)
		binary.LittleEndian.PutUint16(pcm[index*2:], uint16(sample))
	}
	packets, err := EncodeOpusPCM(pcm, sampleRate, 1, 60)
	if errors.Is(err, ErrOpusUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) != 1 || len(packets[0]) == 0 {
		t.Fatalf("unexpected packets: count=%d", len(packets))
	}
	decoder, err := NewOpusDecoder(sampleRate, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	decoded, err := decoder.Decode(packets[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) != len(pcm) {
		t.Fatalf("decoded PCM length = %d, want %d", len(decoded), len(pcm))
	}
}

func TestOpusStreamEncoderBuffersAndFlushesPartialFrames(t *testing.T) {
	const sampleRate = 24000
	const channels = 1
	const frameDurationMS = 20
	pcm := make([]byte, sampleRate*channels*2*35/1000)
	for index := 0; index < len(pcm)/2; index++ {
		binary.LittleEndian.PutUint16(pcm[index*2:], uint16(int16((index%96-48)*160)))
	}
	encoder, err := NewOpusEncoder(sampleRate, channels, frameDurationMS)
	if errors.Is(err, ErrOpusUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()

	firstBytes := sampleRate * channels * 2 * 10 / 1000
	packets, err := encoder.EncodePCM(pcm[:firstBytes])
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) != 0 {
		t.Fatalf("10 ms partial input produced %d packets, want 0", len(packets))
	}
	packets, err = encoder.EncodePCM(pcm[firstBytes:])
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) != 1 {
		t.Fatalf("35 ms total input produced %d full packets, want 1", len(packets))
	}
	last, err := encoder.Flush()
	if err != nil {
		t.Fatal(err)
	}
	if len(last) == 0 {
		t.Fatal("flush did not emit the padded final packet")
	}
	packets = append(packets, last)

	decoder, err := NewOpusDecoder(sampleRate, channels)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	decodedBytes := 0
	for _, packet := range packets {
		decoded, decodeErr := decoder.Decode(packet)
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if len(decoded) != sampleRate*channels*2*frameDurationMS/1000 {
			t.Fatalf("decoded packet bytes = %d", len(decoded))
		}
		decodedBytes += len(decoded)
	}
	if decodedBytes != sampleRate*channels*2*40/1000 {
		t.Fatalf("decoded bytes = %d, want 40 ms", decodedBytes)
	}
}

func TestOpusStreamEncoderRestartUsesFreshState(t *testing.T) {
	const sampleRate = 24000
	pcm := make([]byte, sampleRate*2*20/1000)
	for index := 0; index < len(pcm)/2; index++ {
		binary.LittleEndian.PutUint16(pcm[index*2:], uint16(int16((index%64-32)*240)))
	}
	encodeFirst := func() []byte {
		encoder, err := NewOpusEncoder(sampleRate, 1, 20)
		if errors.Is(err, ErrOpusUnavailable) {
			t.Skip(err)
		}
		if err != nil {
			t.Fatal(err)
		}
		packets, err := encoder.EncodePCM(pcm)
		encoder.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(packets) != 1 {
			t.Fatalf("packet count = %d, want 1", len(packets))
		}
		if _, err := encoder.EncodePCM(pcm); err == nil {
			t.Fatal("closed encoder accepted PCM")
		}
		return packets[0]
	}
	first := encodeFirst()
	second := encodeFirst()
	if string(first) != string(second) {
		t.Fatal("fresh encoders produced different first packets")
	}
}

func BenchmarkOpusStreamEncode20MS(b *testing.B) {
	const sampleRate = 24000
	const channels = 1
	const frameDurationMS = 20
	pcm := make([]byte, sampleRate*channels*2*frameDurationMS/1000)
	for index := 0; index < len(pcm)/2; index++ {
		binary.LittleEndian.PutUint16(pcm[index*2:], uint16(int16((index%96-48)*160)))
	}
	encoder, err := NewOpusEncoder(sampleRate, channels, frameDurationMS)
	if errors.Is(err, ErrOpusUnavailable) {
		b.Skip(err)
	}
	if err != nil {
		b.Fatal(err)
	}
	defer encoder.Close()
	b.SetBytes(int64(len(pcm)))
	b.ReportAllocs()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		packets, encodeErr := encoder.EncodePCM(pcm)
		if encodeErr != nil {
			b.Fatal(encodeErr)
		}
		if len(packets) != 1 {
			b.Fatalf("packet count = %d, want 1", len(packets))
		}
	}
}

func BenchmarkOpusDecode20MS(b *testing.B) {
	const sampleRate = 16000
	const channels = 1
	const frameDurationMS = 20
	pcm := make([]byte, sampleRate*channels*2*frameDurationMS/1000)
	for index := 0; index < len(pcm)/2; index++ {
		binary.LittleEndian.PutUint16(pcm[index*2:], uint16(int16((index%80-40)*200)))
	}
	packets, err := EncodeOpusPCM(pcm, sampleRate, channels, frameDurationMS)
	if errors.Is(err, ErrOpusUnavailable) {
		b.Skip(err)
	}
	if err != nil {
		b.Fatal(err)
	}
	decoder, err := NewOpusDecoder(sampleRate, channels)
	if err != nil {
		b.Fatal(err)
	}
	defer decoder.Close()
	b.SetBytes(int64(len(pcm)))
	b.ReportAllocs()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		decoded, decodeErr := decoder.Decode(packets[0])
		if decodeErr != nil {
			b.Fatal(decodeErr)
		}
		if len(decoded) != len(pcm) {
			b.Fatalf("decoded PCM bytes = %d, want %d", len(decoded), len(pcm))
		}
	}
}
