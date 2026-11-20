package audio

import "testing"

func TestRecognizeFirmwareHeader(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   string
	}{
		{
			name: "raw default when compression macros are absent",
			header: `
#ifndef __LISA_WEBSOCKET__
#define __LISA_WEBSOCKET__
#endif
`,
			want: CodecPCM16,
		},
		{
			name: "commented ico macro is still raw pcm16",
			header: `
// #define SEND_AUDIO_BY_SPEEX
// Local device-gateway accepts raw PCM16 audio.
// #define SEN_AUDIO_BY_ICO
`,
			want: CodecPCM16,
		},
		{
			name: "block commented ico macro is still raw pcm16",
			header: `
/*
#define SEN_AUDIO_BY_ICO
*/
`,
			want: CodecPCM16,
		},
		{
			name: "active ico macro",
			header: `
#define SEN_AUDIO_BY_ICO
`,
			want: CodecICO,
		},
		{
			name: "active speex macro",
			header: `
#define SEND_AUDIO_BY_SPEEX
`,
			want: CodecSpeex,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RecognizeFirmwareHeader(tt.header); got != tt.want {
				t.Fatalf("RecognizeFirmwareHeader() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDecodePCM16RejectsOddByteFrames(t *testing.T) {
	decoder := NewDecoder(DecoderOptions{})
	if _, err := decoder.Decode(CodecRaw, []byte{0x01}); err != ErrInvalidPCM16Frame {
		t.Fatalf("Decode(raw odd byte) error = %v, want %v", err, ErrInvalidPCM16Frame)
	}
	if pcm, err := decoder.Decode(CodecRaw, []byte{0x01, 0x00}); err != nil || len(pcm) != 2 {
		t.Fatalf("Decode(raw pcm16) = len %d, err %v", len(pcm), err)
	}
}
