package audio

import "errors"

var ErrOpusUnavailable = errors.New("Opus support is unavailable; build device-gateway with CGO and libopus")

type OpusDecoder interface {
	Decode(packet []byte) ([]byte, error)
	Close()
}

type OpusEncoder interface {
	EncodePCM(pcm []byte) ([][]byte, error)
	Flush() ([]byte, error)
	Close()
}
