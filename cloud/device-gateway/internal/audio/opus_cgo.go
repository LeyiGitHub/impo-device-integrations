//go:build cgo

package audio

/*
#cgo pkg-config: opus
#include <opus.h>

static int opus_encoder_set_bitrate(OpusEncoder *encoder, int bitrate) {
	return opus_encoder_ctl(encoder, OPUS_SET_BITRATE(bitrate));
}

static int opus_encoder_set_complexity(OpusEncoder *encoder, int complexity) {
	return opus_encoder_ctl(encoder, OPUS_SET_COMPLEXITY(complexity));
}

static int opus_encoder_set_dtx(OpusEncoder *encoder, int enabled) {
	return opus_encoder_ctl(encoder, OPUS_SET_DTX(enabled));
}

static int opus_encoder_set_inband_fec(OpusEncoder *encoder, int enabled) {
	return opus_encoder_ctl(encoder, OPUS_SET_INBAND_FEC(enabled));
}
*/
import "C"

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

type nativeOpusDecoder struct {
	mu         sync.Mutex
	ptr        *C.OpusDecoder
	sampleRate int
	channels   int
}

type nativeOpusEncoder struct {
	mu              sync.Mutex
	ptr             *C.OpusEncoder
	sampleRate      int
	channels        int
	frameDurationMS int
	pendingPCM      []byte
	packetScratch   []byte
}

const maxOpusPacketBytes = 1275

var nativePCM16LittleEndian = func() bool {
	value := uint16(1)
	return *(*byte)(unsafe.Pointer(&value)) == 1
}()

func OpusAvailable() bool {
	return true
}

func NewOpusDecoder(sampleRate, channels int) (OpusDecoder, error) {
	if !validOpusFormat(sampleRate, channels) {
		return nil, fmt.Errorf("invalid Opus decoder format: %d Hz, %d channels", sampleRate, channels)
	}
	var code C.int
	ptr := C.opus_decoder_create(C.opus_int32(sampleRate), C.int(channels), &code)
	if ptr == nil || code != C.OPUS_OK {
		return nil, opusError("create decoder", code)
	}
	return &nativeOpusDecoder{ptr: ptr, sampleRate: sampleRate, channels: channels}, nil
}

func (d *nativeOpusDecoder) Decode(packet []byte) ([]byte, error) {
	if len(packet) == 0 {
		return nil, errors.New("Opus packet is empty")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ptr == nil {
		return nil, errors.New("Opus decoder is closed")
	}
	packetSamplesPerChannel := C.opus_decoder_get_nb_samples(
		d.ptr,
		(*C.uchar)(unsafe.Pointer(&packet[0])),
		C.opus_int32(len(packet)),
	)
	if packetSamplesPerChannel < 0 {
		return nil, opusError("inspect packet", C.int(packetSamplesPerChannel))
	}
	if packetSamplesPerChannel == 0 {
		return nil, errors.New("Opus packet has no audio samples")
	}
	pcm := make([]byte, int(packetSamplesPerChannel)*d.channels*2)
	var output *C.opus_int16
	var samples []int16
	if nativePCM16LittleEndian {
		output = (*C.opus_int16)(unsafe.Pointer(&pcm[0]))
	} else {
		samples = make([]int16, int(packetSamplesPerChannel)*d.channels)
		output = (*C.opus_int16)(unsafe.Pointer(&samples[0]))
	}
	decoded := C.opus_decode(
		d.ptr,
		(*C.uchar)(unsafe.Pointer(&packet[0])),
		C.opus_int32(len(packet)),
		output,
		C.int(packetSamplesPerChannel),
		0,
	)
	if decoded < 0 {
		return nil, opusError("decode packet", C.int(decoded))
	}
	pcm = pcm[:int(decoded)*d.channels*2]
	if !nativePCM16LittleEndian {
		for index, sample := range samples[:int(decoded)*d.channels] {
			binary.LittleEndian.PutUint16(pcm[index*2:], uint16(sample))
		}
	}
	return pcm, nil
}

func (d *nativeOpusDecoder) Close() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ptr != nil {
		C.opus_decoder_destroy(d.ptr)
		d.ptr = nil
	}
}

func NewOpusEncoder(sampleRate, channels, frameDurationMS int) (OpusEncoder, error) {
	return newOpusEncoder(sampleRate, channels, frameDurationMS, true)
}

func newOpusEncoder(sampleRate, channels, frameDurationMS int, configureStream bool) (OpusEncoder, error) {
	if !validOpusFormat(sampleRate, channels) {
		return nil, fmt.Errorf("invalid Opus encoder format: %d Hz, %d channels", sampleRate, channels)
	}
	if !validOpusFrameDuration(frameDurationMS) {
		return nil, fmt.Errorf("unsupported Opus frame duration: %d ms", frameDurationMS)
	}

	var code C.int
	encoder := C.opus_encoder_create(C.opus_int32(sampleRate), C.int(channels), C.OPUS_APPLICATION_AUDIO, &code)
	if encoder == nil || code != C.OPUS_OK {
		return nil, opusError("create encoder", code)
	}
	if configureStream {
		bitrate := 32000 * channels
		if code = C.opus_encoder_set_bitrate(encoder, C.int(bitrate)); code == C.OPUS_OK {
			code = C.opus_encoder_set_complexity(encoder, 4)
		}
		if code == C.OPUS_OK {
			code = C.opus_encoder_set_dtx(encoder, 0)
		}
		if code == C.OPUS_OK {
			code = C.opus_encoder_set_inband_fec(encoder, 0)
		}
		if code != C.OPUS_OK {
			C.opus_encoder_destroy(encoder)
			return nil, opusError("configure encoder", code)
		}
	}
	frameBytes := sampleRate * channels * 2 * frameDurationMS / 1000
	return &nativeOpusEncoder{
		ptr: encoder, sampleRate: sampleRate, channels: channels,
		frameDurationMS: frameDurationMS,
		pendingPCM:      make([]byte, 0, frameBytes),
		packetScratch:   make([]byte, maxOpusPacketBytes),
	}, nil
}

func (e *nativeOpusEncoder) EncodePCM(pcm []byte) ([][]byte, error) {
	if len(pcm) == 0 {
		return nil, nil
	}
	if len(pcm)%(e.channels*2) != 0 {
		return nil, errors.New("invalid PCM16 audio")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ptr == nil {
		return nil, errors.New("Opus encoder is closed")
	}
	frameBytes := e.sampleRate * e.channels * 2 * e.frameDurationMS / 1000
	packets := make([][]byte, 0, (len(e.pendingPCM)+len(pcm))/frameBytes)
	input := pcm
	if len(e.pendingPCM) > 0 {
		needed := frameBytes - len(e.pendingPCM)
		if needed > len(input) {
			e.pendingPCM = append(e.pendingPCM, input...)
			return packets, nil
		}
		e.pendingPCM = append(e.pendingPCM, input[:needed]...)
		packet, err := e.encodeFrameLocked(e.pendingPCM)
		if err != nil {
			return nil, err
		}
		packets = append(packets, packet)
		e.pendingPCM = e.pendingPCM[:0]
		input = input[needed:]
	}
	for len(input) >= frameBytes {
		packet, err := e.encodeFrameLocked(input[:frameBytes])
		if err != nil {
			return nil, err
		}
		packets = append(packets, packet)
		input = input[frameBytes:]
	}
	if len(input) > 0 {
		e.pendingPCM = append(e.pendingPCM, input...)
	}
	return packets, nil
}

func (e *nativeOpusEncoder) Flush() ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ptr == nil {
		return nil, errors.New("Opus encoder is closed")
	}
	if len(e.pendingPCM) == 0 {
		return nil, nil
	}
	frameBytes := e.sampleRate * e.channels * 2 * e.frameDurationMS / 1000
	pendingBytes := len(e.pendingPCM)
	e.pendingPCM = e.pendingPCM[:frameBytes]
	clear(e.pendingPCM[pendingBytes:])
	packet, err := e.encodeFrameLocked(e.pendingPCM)
	e.pendingPCM = e.pendingPCM[:0]
	return packet, err
}

func (e *nativeOpusEncoder) encodeFrameLocked(pcm []byte) ([]byte, error) {
	frameSamplesPerChannel := e.sampleRate * e.frameDurationMS / 1000
	var input *C.opus_int16
	var samples []int16
	if nativePCM16LittleEndian {
		input = (*C.opus_int16)(unsafe.Pointer(&pcm[0]))
	} else {
		samples = make([]int16, len(pcm)/2)
		for index := range samples {
			samples[index] = int16(binary.LittleEndian.Uint16(pcm[index*2:]))
		}
		input = (*C.opus_int16)(unsafe.Pointer(&samples[0]))
	}
	packet := e.packetScratch
	encoded := C.opus_encode(
		e.ptr,
		input,
		C.int(frameSamplesPerChannel),
		(*C.uchar)(unsafe.Pointer(&packet[0])),
		C.opus_int32(len(packet)),
	)
	if encoded < 0 {
		return nil, opusError("encode frame", C.int(encoded))
	}
	result := make([]byte, int(encoded))
	copy(result, packet[:int(encoded)])
	return result, nil
}

func (e *nativeOpusEncoder) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ptr != nil {
		C.opus_encoder_destroy(e.ptr)
		e.ptr = nil
	}
	e.pendingPCM = nil
	e.packetScratch = nil
}

func EncodeOpusPCM(pcm []byte, sampleRate, channels, frameDurationMS int) ([][]byte, error) {
	if len(pcm) == 0 || !validOpusFormat(sampleRate, channels) || len(pcm)%(channels*2) != 0 {
		return nil, errors.New("invalid PCM16 audio")
	}
	// Preserve Xiaozhi and existing helper behavior: the legacy one-shot path
	// keeps libopus defaults. Direct AIUI streaming uses NewOpusEncoder and its
	// explicit bitrate/complexity/DTX/FEC contract.
	encoder, err := newOpusEncoder(sampleRate, channels, frameDurationMS, false)
	if err != nil {
		return nil, err
	}
	defer encoder.Close()
	packets, err := encoder.EncodePCM(pcm)
	if err != nil {
		return nil, err
	}
	last, err := encoder.Flush()
	if err != nil {
		return nil, err
	}
	if len(last) > 0 {
		packets = append(packets, last)
	}
	return packets, nil
}

func validOpusFormat(sampleRate, channels int) bool {
	switch sampleRate {
	case 8000, 12000, 16000, 24000, 48000:
	default:
		return false
	}
	return channels == 1 || channels == 2
}

func validOpusFrameDuration(durationMS int) bool {
	switch durationMS {
	case 5, 10, 20, 40, 60:
		return true
	default:
		return false
	}
}

func opusError(operation string, code C.int) error {
	return fmt.Errorf("Opus %s failed: %s (%d)", operation, C.GoString(C.opus_strerror(code)), int(code))
}
