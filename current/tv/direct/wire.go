// The framing follows the pinned Impo Gadget SDK in vendor/impo_gadget_sdk.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flynn/noise"
	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/encoding/protowire"
)

type obj = map[string]any

func num(k protowire.Number, v uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, k, protowire.VarintType), v)
}
func blob(k protowire.Number, v []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, k, protowire.BytesType), v)
}

type fields struct {
	n map[protowire.Number]uint64
	b map[protowire.Number][]byte
}

func parse(data []byte) (fields, error) {
	f := fields{map[protowire.Number]uint64{}, map[protowire.Number][]byte{}}
	for len(data) > 0 {
		k, t, n := protowire.ConsumeTag(data)
		if n < 0 {
			return f, io.ErrUnexpectedEOF
		}
		data = data[n:]
		switch t {
		case protowire.VarintType:
			v, l := protowire.ConsumeVarint(data)
			if l < 0 {
				return f, io.ErrUnexpectedEOF
			}
			f.n[k] = v
			data = data[l:]
		case protowire.BytesType:
			v, l := protowire.ConsumeBytes(data)
			if l < 0 {
				return f, io.ErrUnexpectedEOF
			}
			f.b[k] = v
			data = data[l:]
		default:
			return f, errors.New("invalid protocol field")
		}
	}
	return f, nil
}

type link struct {
	quiet           bool
	chat            atomic.Pointer[chatExchange]
	lastTraffic     atomic.Int64
	mu              sync.Mutex
	probe           atomic.Uint64
	confirmed       atomic.Uint64
	ws              *websocket.Conn
	send, recv      *noise.CipherState
	seq             uint64
	stream          uint64
	media           []byte
	mediaStatus     uint64
	mediaDone       bool
	pending         []byte
	assembly        []byte
	part, total, id uint64
}

func (l *link) write(data []byte) error {
	l.ws.SetWriteDeadline(time.Now().Add(8 * time.Second))
	return l.ws.WriteMessage(websocket.BinaryMessage, data)
}
func (l *link) handshake() error {
	cs := noise.NewCipherSuite(noise.DH25519, noise.CipherAESGCM, noise.HashSHA256)
	kp, e := cs.GenerateKeypair(rand.Reader)
	if e != nil {
		return e
	}
	h, e := noise.NewHandshakeState(noise.Config{CipherSuite: cs, Pattern: noise.HandshakeXX, Initiator: true, StaticKeypair: kp})
	if e != nil {
		return e
	}
	m, _, _, e := h.WriteMessage(nil, nil)
	if e != nil {
		return e
	}
	if e = l.write(m); e != nil {
		return e
	}
	l.ws.SetReadDeadline(time.Now().Add(15 * time.Second))
	t, m, e := l.ws.ReadMessage()
	if e != nil {
		return e
	}
	if t != 2 {
		return errors.New("handshake type")
	}
	if _, _, _, e = h.ReadMessage(nil, m); e != nil {
		return e
	}
	m, l.send, l.recv, e = h.WriteMessage(nil, nil)
	if e != nil {
		return e
	}
	return l.write(m)
}
func (l *link) frame(k protowire.Number, body []byte) error {
	return l.streamFrame(1, k, body)
}
func (l *link) streamFrame(stream uint64, k protowire.Number, body []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	service := blob(2, append(num(1, stream), blob(k, body)...))
	l.seq++
	plain := bytes.Join([][]byte{num(1, l.seq), num(3, 1), blob(4, service)}, nil)
	encrypted, e := l.send.Encrypt(nil, nil, plain)
	if e != nil {
		return e
	}
	return l.write(encrypted)
}
func (l *link) message(value obj) error {
	d, e := json.Marshal(value)
	if e != nil {
		return e
	}
	return l.frame(4, blob(1, append(binary.LittleEndian.AppendUint32(nil, uint32(len(d))), d...)))
}
func (l *link) read() ([]obj, error) {
	t, raw, e := l.ws.ReadMessage()
	if e != nil {
		return nil, e
	}
	if t != 2 {
		return nil, errors.New("frame type")
	}
	d, e := l.recv.Decrypt(nil, nil, raw)
	if e != nil {
		return nil, e
	}
	fr, e := parse(d)
	if e != nil {
		return nil, e
	}
	total, part, id := fr.n[3], fr.n[2], fr.n[1]
	if total < 1 || total > 32 || part != l.part || (part != 0 && (id != l.id || total != l.total)) || len(l.assembly)+len(fr.b[4]) > 1<<20 {
		return nil, errors.New("invalid chunk")
	}
	l.total, l.id = total, id
	l.assembly = append(l.assembly, fr.b[4]...)
	l.part++
	if l.part < total {
		return nil, nil
	}
	svc, e := parse(l.assembly)
	l.assembly = nil
	l.part = 0
	if e != nil {
		return nil, e
	}
	frame, e := parse(svc.b[1])
	if e != nil {
		return nil, e
	}
	l.lastTraffic.Store(time.Now().Unix())
	if l.chatFrame(frame.n[1], frame) {
		return nil, nil
	}
	if sid := frame.n[1]; sid >= 1000000000 && sid <= l.probe.Load() && l.probe.Load()-sid <= 4 {
		if data, ok := frame.b[3]; ok {
			head, err := parse(data)
			if err != nil || head.n[1] != 200 {
				return nil, errors.New("identity rejected")
			}
			if sid > l.confirmed.Load() {
				l.confirmed.Store(sid)
			}
			if !l.quiet {
				postStatus("IMPO 链路已响应")
			}
		}
		return nil, nil
	}
	if frame.n[1] != 1 {
		if frame.n[1] == l.stream && !l.mediaDone {
			var body []byte
			if head, ok := frame.b[3]; ok {
				f, err := parse(head)
				if err != nil {
					return nil, err
				}
				l.mediaStatus = f.n[1]
				l.mediaDone = f.n[4] != 0
				body = f.b[3]
			} else if part, ok := frame.b[4]; ok {
				f, err := parse(part)
				if err != nil {
					return nil, err
				}
				l.mediaDone = f.n[2] != 0
				body = f.b[1]
			} else {
				l.mediaDone = true
				l.mediaStatus = 0
			}
			if len(l.media)+len(body) > 4<<20 {
				return nil, errors.New("speech exceeds limit")
			}
			l.media = append(l.media, body...)
		}
		return nil, nil
	}
	var chunk []byte
	if r, ok := frame.b[3]; ok {
		f, e := parse(r)
		if e != nil || f.n[1] >= 400 || f.n[4] != 0 {
			return nil, errors.New("control refused")
		}
		chunk = f.b[3]
	} else if r, ok := frame.b[4]; ok {
		f, e := parse(r)
		if e != nil || f.n[2] != 0 {
			return nil, io.EOF
		}
		chunk = f.b[1]
	} else {
		return nil, io.EOF
	}
	l.pending = append(l.pending, chunk...)
	var items []obj
	for len(l.pending) >= 4 {
		n := int64(binary.LittleEndian.Uint32(l.pending))
		if n > 1<<20 {
			return nil, errors.New("message limit")
		}
		if int64(len(l.pending))-4 < n {
			break
		}
		if n > 0 {
			var v obj
			if e = json.Unmarshal(l.pending[4:4+n], &v); e != nil {
				return nil, e
			}
			items = append(items, v)
		}
		l.pending = l.pending[4+n:]
	}
	return items, nil
}

func (l *link) synthesize(text string, deadline time.Time) ([]byte, error) {
	if len([]rune(text)) < 1 || len([]rune(text)) > 80 {
		return nil, errors.New("invalid text")
	}
	body, _ := json.Marshal(obj{"text": text})
	header := func(key, value string) []byte {
		return blob(3, append(blob(1, []byte(key)), blob(2, []byte(value))...))
	}
	request := bytes.Join([][]byte{blob(1, []byte("POST")), blob(2, []byte("/tts")), header("Content-Type", "application/json"), header("Accept", "audio/wav"), header("x-request-id", uid()), header("x-app-id", "hatch-web"), blob(4, body), num(5, 1)}, nil)
	if l.stream < 2 {
		l.stream = 2
	} else {
		l.stream++
	}
	l.media = nil
	l.mediaDone = false
	l.mediaStatus = 0
	if e := l.streamFrame(l.stream, 2, request); e != nil {
		return nil, e
	}
	for !l.mediaDone && time.Now().Before(deadline) {
		l.ws.SetReadDeadline(deadline)
		items, e := l.read()
		if e != nil {
			return nil, e
		}
		for _, m := range items {
			if m["event"] == "link.unpaired" || m["event"] == "node.unpaired" {
				return nil, errors.New("pairing removed")
			}
			if m["method"] == "link.invoke" {
				if e = l.message(obj{"method": "link.result", "id": m["id"], "ok": false, "error": obj{"code": "busy", "message": "TV is synthesizing speech"}}); e != nil {
					return nil, e
				}
			}
		}
	}
	l.ws.SetReadDeadline(time.Now().Add(55 * time.Second))
	data := l.media
	l.media = nil
	if !l.mediaDone || l.mediaStatus != 200 || len(data) < 44 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, errors.New("invalid speech response")
	}
	return data, nil
}
