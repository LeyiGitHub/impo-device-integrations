package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

func PCM16WAV(pcm []byte, sampleRate, channels int) ([]byte, error) {
	if len(pcm) == 0 || len(pcm)%2 != 0 || sampleRate <= 0 || channels <= 0 || channels > 8 {
		return nil, errors.New("invalid PCM16 audio")
	}
	if len(pcm) > int(^uint32(0))-36 {
		return nil, errors.New("PCM16 audio is too large for WAV")
	}
	output := make([]byte, 44+len(pcm))
	copy(output[0:4], "RIFF")
	binary.LittleEndian.PutUint32(output[4:8], uint32(36+len(pcm)))
	copy(output[8:12], "WAVE")
	copy(output[12:16], "fmt ")
	binary.LittleEndian.PutUint32(output[16:20], 16)
	binary.LittleEndian.PutUint16(output[20:22], 1)
	binary.LittleEndian.PutUint16(output[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(output[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(output[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(output[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(output[34:36], 16)
	copy(output[36:40], "data")
	binary.LittleEndian.PutUint32(output[40:44], uint32(len(pcm)))
	copy(output[44:], pcm)
	return output, nil
}

// PCM16StreamingWAVHeader returns a WAV header whose length fields are set to
// their largest 32-bit value. This is the conventional header used for a WAV
// payload whose final size is not known when the HTTP response begins.
//
// The caller must append PCM16 little-endian data and close the HTTP response
// when the stream is complete. It is intentionally kept separate from
// PCM16WAV: normal TTS delivery continues to use an exact-size WAV file.
func PCM16StreamingWAVHeader(sampleRate, channels int) ([]byte, error) {
	if sampleRate <= 0 || channels <= 0 || channels > 8 {
		return nil, errors.New("invalid PCM16 stream format")
	}
	header := make([]byte, 44)
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], ^uint32(0))
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(header[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(header[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(header[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], ^uint32(0))
	return header, nil
}

const (
	CodecPCM16 = "pcm16"
	CodecOpus  = "opus"
	CodecRaw   = "raw"
	CodecICO   = "ico"
	CodecSpeex = "speex"
)

var (
	ErrICODecoderUnavailable = errors.New("ico audio is not supported because DEVICE_GATEWAY_ICO_DECODE_CMD is not configured")
	ErrUnsupportedCodec      = errors.New("audio codec is unsupported")
	ErrInvalidPCM16Frame     = errors.New("invalid PCM16 audio frame")
)

type DecoderOptions struct {
	ICODecodeCommand string
	ICODecodeTimeout time.Duration
}

type Decoder struct {
	icoCommand    []string
	icoTimeout    time.Duration
	icoPersistent *persistentICODecoder
}

func NewDecoder(options DecoderOptions) Decoder {
	timeout := options.ICODecodeTimeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	command := strings.TrimSpace(options.ICODecodeCommand)
	persistent := strings.HasPrefix(command, "persistent:")
	if persistent {
		command = strings.TrimSpace(strings.TrimPrefix(command, "persistent:"))
	}
	fields := strings.Fields(command)
	decoder := Decoder{
		icoCommand: fields,
		icoTimeout: timeout,
	}
	if persistent && len(fields) > 0 {
		decoder.icoPersistent = newPersistentICODecoder(fields, timeout)
	}
	return decoder
}

func NormalizeCodec(codec string) string {
	codec = strings.ToLower(strings.TrimSpace(codec))
	switch codec {
	case "", CodecRaw:
		return CodecPCM16
	default:
		return codec
	}
}

func RecognizeFirmwareHeader(header string) string {
	header = stripCComments(header)
	if cMacroDefined(header, "SEN_AUDIO_BY_ICO") {
		return CodecICO
	}
	if cMacroDefined(header, "SEND_AUDIO_BY_SPEEX") {
		return CodecSpeex
	}
	return CodecPCM16
}

func cMacroDefined(source, macro string) bool {
	for _, line := range strings.Split(source, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && fields[0] == "#define" && fields[1] == macro {
			return true
		}
	}
	return false
}

func stripCComments(source string) string {
	var out strings.Builder
	inBlock := false
	for i := 0; i < len(source); i++ {
		if inBlock {
			if source[i] == '*' && i+1 < len(source) && source[i+1] == '/' {
				inBlock = false
				i++
				continue
			}
			if source[i] == '\n' {
				out.WriteByte('\n')
			}
			continue
		}
		if source[i] == '/' && i+1 < len(source) {
			switch source[i+1] {
			case '/':
				for i < len(source) && source[i] != '\n' {
					i++
				}
				if i < len(source) {
					out.WriteByte('\n')
				}
				continue
			case '*':
				inBlock = true
				i++
				continue
			}
		}
		out.WriteByte(source[i])
	}
	return out.String()
}

func (d Decoder) Supports(codec string) bool {
	switch NormalizeCodec(codec) {
	case CodecPCM16:
		return true
	case CodecICO:
		return len(d.icoCommand) > 0
	default:
		return false
	}
}

func (d Decoder) Decode(codec string, payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, errors.New("audio frame is empty")
	}
	switch NormalizeCodec(codec) {
	case CodecPCM16:
		if len(payload)%2 != 0 {
			return nil, ErrInvalidPCM16Frame
		}
		return append([]byte(nil), payload...), nil
	case CodecICO:
		return d.decodeICO(payload)
	default:
		return nil, ErrUnsupportedCodec
	}
}

func (d Decoder) decodeICO(payload []byte) ([]byte, error) {
	if len(d.icoCommand) == 0 {
		return nil, ErrICODecoderUnavailable
	}
	if d.icoPersistent != nil {
		return d.icoPersistent.Decode(payload)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d.icoTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, d.icoCommand[0], d.icoCommand[1:]...)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("ico_decode timeout: %w", ctx.Err())
		}
		return nil, fmt.Errorf("ico_decode failed: %w", err)
	}
	pcm := stdout.Bytes()
	if len(pcm) == 0 {
		return nil, errors.New("ico_decode produced no pcm16 output")
	}
	if len(pcm)%2 != 0 {
		return nil, fmt.Errorf("ico_decode produced odd pcm16 byte length: %d", len(pcm))
	}
	return append([]byte(nil), pcm...), nil
}

func (d Decoder) Close() error {
	if d.icoPersistent == nil {
		return nil
	}
	return d.icoPersistent.Close()
}

func ValidateIncoming(codec string, payload []byte) error {
	_, err := NewDecoder(DecoderOptions{}).Decode(codec, payload)
	return err
}
