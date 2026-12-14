package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type chatPacket struct {
	stream uint64
	status uint64
	data   []byte
	end    bool
}
type chatExchange struct {
	first    uint64
	packets  chan chatPacket
	overflow chan struct{}
}

func (l *link) chatFrame(id uint64, f fields) bool {
	x := l.chat.Load()
	if x == nil || (id != x.first && id != x.first+1) {
		return false
	}
	p := chatPacket{stream: id}
	if b, ok := f.b[3]; ok {
		h, e := parse(b)
		if e == nil {
			p.status = h.n[1]
			p.data = h.b[3]
			p.end = h.n[4] != 0
		} else {
			p.end = true
		}
	} else if b, ok := f.b[4]; ok {
		h, e := parse(b)
		if e == nil {
			p.data = h.b[1]
			p.end = h.n[2] != 0
		} else {
			p.end = true
		}
	} else {
		p.end = true
	}
	select {
	case x.packets <- p:
	default:
		select {
		case x.overflow <- struct{}{}:
		default:
		}
	}
	return true
}

func (l *link) chatPost(id uint64, path string, body obj, accept, request string) error {
	data, _ := json.Marshal(body)
	wire := append(blob(1, []byte("POST")), blob(2, []byte(path))...)
	for _, kv := range [][2]string{{"Content-Type", "application/json"}, {"Accept", accept}, {"x-app-id", "impogadget"}, {"x-request-id", request}} {
		wire = append(wire, blob(3, append(blob(1, []byte(kv[0])), blob(2, []byte(kv[1]))...))...)
	}
	wire = append(wire, blob(4, data)...)
	wire = append(wire, num(5, 1)...)
	return l.streamFrame(id, 2, wire)
}

var chatSequence atomic.Uint64

func (l *link) converse(node, message, session string, done <-chan struct{}) (string, error) {
	first := 100000 + chatSequence.Add(2)
	x := &chatExchange{first: first, packets: make(chan chatPacket, 64), overflow: make(chan struct{}, 1)}
	l.chat.Store(x)
	defer l.chat.Store(nil)
	defer l.streamFrame(first, 5, num(1, 1))
	if err := l.chatPost(first, "/chat/subscribe", obj{}, "application/x-ndjson", uid()); err != nil {
		return "", err
	}
	deadline := time.NewTimer(120 * time.Second)
	defer deadline.Stop()
	var sent bool
	var ack, lines []byte
	parents := map[string]bool{}
	finals := map[string]string{}
	linked := map[string]string{}
	for {
		select {
		case <-done:
			return "", errors.New("连接已中断，发送结果未确认")
		case <-x.overflow:
			return "", errors.New("对话事件过多")
		case <-deadline.C:
			return "", errors.New("等待回复超时，可在 IMPO 查看会话")
		case p := <-x.packets:
			if p.status != 0 && (p.status < 200 || p.status >= 300) {
				return "", fmt.Errorf("IMPO 对话 HTTP %d", p.status)
			}
			if p.stream == first+1 {
				ack = append(ack, p.data...)
				if len(ack) > 32768 {
					return "", errors.New("无效的发送回执")
				}
				if p.end {
					var a obj
					if json.Unmarshal(ack, &a) != nil {
						return "", errors.New("没有收到发送回执")
					}
					if r, ok := a["result"].(map[string]any); ok {
						a = r
					}
					for _, k := range []string{"message_id", "reply_to_message_id"} {
						if v, ok := a[k].(string); ok && v != "" {
							parents[v] = true
						}
					}
					if len(parents) == 0 {
						return "", errors.New("缺少消息编号")
					}
				}
			} else {
				if !sent && p.status >= 200 && p.status < 300 {
					sent = true
					request := obj{"message": message, "session_id": session, "output_modality": "text"}
					if node != "" {
						request["device_id"] = node
					}
					if err := l.chatPost(first+1, "/chat/stream", request, "application/json", uid()); err != nil {
						return "", err
					}
				}
				lines = append(lines, p.data...)
				if len(lines) > 1<<20 {
					return "", errors.New("对话事件过长")
				}
				for {
					i := bytes.IndexByte(lines, '\n')
					if i < 0 {
						break
					}
					var ev struct {
						Type    string
						Event   string
						Payload struct {
							MessageID string `json:"message_id"`
							Parent    string `json:"reply_to_message_id"`
							ParentID  string `json:"parent_message_id"`
							Text      string `json:"text"`
							Content   string `json:"content"`
							Display   string `json:"display_text"`
							Ready     *bool  `json:"display_text_ready"`
						}
					}
					e := json.Unmarshal(lines[:i], &ev)
					lines = lines[i+1:]
					if e != nil || ev.Type != "event" {
						continue
					}
					v := ev.Payload
					if v.MessageID == "" {
						continue
					}
					if v.Parent == "" {
						v.Parent = v.ParentID
					}
					if v.Parent != "" {
						linked[v.MessageID] = v.Parent
					}
					if ev.Event == "message.assistant" || ev.Event == "delta.message_done" {
						if v.Ready == nil || *v.Ready {
							for _, s := range []string{v.Display, v.Content, v.Text} {
								if strings.TrimSpace(s) != "" && len(s) <= 32768 {
									finals[v.MessageID] = s
									break
								}
							}
						}
					}
					if len(finals)+len(linked) > 1024 {
						return "", errors.New("对话过长")
					}
				}
				if p.end {
					return "", errors.New("回复订阅已结束")
				}
			}
			for id, s := range finals {
				if parents[linked[id]] {
					return s, nil
				}
			}
		}
	}
}

// The socket lives inside this application's private files directory.
func (l *link) chatServer(node string, done <-chan struct{}) (net.Listener, error) {
	const path = "chat.sock"
	os.Remove(path)
	ln, e := net.Listen("unix", path)
	if e != nil {
		return nil, e
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(130 * time.Second))
				r := bufio.NewReaderSize(c, 8192)
				line, err := r.ReadSlice('\n')
				var q struct{ Text, Session string }
				if err != nil || json.Unmarshal(line, &q) != nil || strings.TrimSpace(q.Text) == "" || len(q.Text) > 2048 || len(q.Session) > 80 {
					return
				}
				answer, err := l.converse(node, q.Text, q.Session, done)
				result := obj{"answer": answer}
				if err != nil {
					result["error"] = err.Error()
				}
				json.NewEncoder(c).Encode(result)
			}()
		}
	}()
	return ln, nil
}
