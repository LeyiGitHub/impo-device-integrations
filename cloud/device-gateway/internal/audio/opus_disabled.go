//go:build !cgo

package audio

func OpusAvailable() bool {
	return false
}

func NewOpusDecoder(_, _ int) (OpusDecoder, error) {
	return nil, ErrOpusUnavailable
}

func NewOpusEncoder(_, _, _ int) (OpusEncoder, error) {
	return nil, ErrOpusUnavailable
}

func EncodeOpusPCM(_ []byte, _, _, _ int) ([][]byte, error) {
	return nil, ErrOpusUnavailable
}
