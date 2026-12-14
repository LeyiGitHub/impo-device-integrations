// The Android foreground service starts this worker under its own UID and owns both pipes.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"context"
	"github.com/gorilla/websocket"
)

type pairing struct {
	Name    string  `json:"display_name"`
	Node    string  `json:"node_id"`
	Product string  `json:"product_id"`
	Access  string  `json:"access_token"`
	Refresh string  `json:"refresh_token"`
	Saved   float64 `json:"access_token_saved_at"`
	API     string  `json:"api_url_v2"`
	Host    string  `json:"noise_host"`
}

var client = http.Client{Transport: newGatewayTransport(), Timeout: 35 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func postStatus(s string) { json.NewEncoder(os.Stdout).Encode(obj{"status": s}) }
func uid() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func api(p pairing, path, token string, body obj, out any) (int, error) {
	method := "GET"
	var reader io.Reader
	if body != nil {
		method = "POST"
		data, e := json.Marshal(body)
		if e != nil {
			return 0, e
		}
		reader = bytes.NewReader(data)
	}
	req, e := http.NewRequest(method, strings.TrimRight(p.API, "/")+path, reader)
	if e != nil {
		return 0, e
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-API-Version", "1.0.0")
	req.Header.Set("Content-Type", "application/json")
	r, e := client.Do(req)
	if e != nil {
		return 0, e
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return r.StatusCode, fmt.Errorf("HTTP %d", r.StatusCode)
	}
	return 200, json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(out)
}
func rotate(p *pairing) error {
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Payload *struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		} `json:"payload"`
	}
	_, e := api(*p, "/device_token/refresh", "hatch_refresh:"+strings.TrimPrefix(p.Refresh, "hatch_refresh:"), obj{"device_id": p.Node}, &t)
	if e != nil {
		return e
	}
	if t.Payload != nil {
		t.Access, t.Refresh = t.Payload.Access, t.Payload.Refresh
	}
	if t.Access == "" || t.Refresh == "" {
		return errors.New("refresh response")
	}
	next := *p
	next.Access, next.Refresh, next.Saved = t.Access, t.Refresh, float64(time.Now().Unix())
	data, _ := json.Marshal(next)
	if e = os.WriteFile("pairing.tmp", data, 0600); e != nil {
		return e
	}
	if e = os.Rename("pairing.tmp", "pairing.json"); e != nil {
		return e
	}
	*p = next
	return nil
}

type vm struct {
	ID      string `json:"vm_id"`
	Name    string `json:"vm_name"`
	Token   string `json:"vm_auth_token"`
	Default bool   `json:"default"`
}

func session(p *pairing, input *bufio.Scanner) error {
	var result struct {
		List []vm `json:"vm_list"`
	}
	if time.Now().Unix()-int64(p.Saved) >= 10800 {
		if e := rotate(p); e != nil {
			return e
		}
	}
	code, e := api(*p, "/fetch_vms", p.Access, nil, &result)
	if code == 401 {
		return rotate(p)
	}
	if e != nil {
		return e
	}
	var v vm
	for _, x := range result.List {
		if x.Token != "" && (v.Token == "" || x.Default) {
			v = x
			if x.Default {
				break
			}
		}
	}
	if v.ID == "" {
		v.ID = v.Name
	}
	if v.ID == "" {
		return errors.New("no VM")
	}
	d := websocket.Dialer{NetDialTLSContext: dialGateway, HandshakeTimeout: 40 * time.Second}
	ws, _, e := d.Dial("wss://"+gatewayTLSName+"/v1/noise?vm_id="+url.QueryEscape(v.ID), http.Header{"Authorization": []string{"Bearer " + v.Token}})
	if e != nil {
		return fmt.Errorf("websocket: %w", e)
	}
	defer ws.Close()
	ws.SetReadLimit(65536)
	l := link{ws: ws}
	if e = l.handshake(); e != nil {
		return fmt.Errorf("noise: %w", e)
	}
	postStatus("加密通道已建立")
	if e = l.frame(2, append(blob(1, []byte("POST")), blob(2, []byte("/link-control"))...)); e != nil {
		return e
	}
	register := uid()
	spec := func(desc string, params obj) obj {
		return obj{"description": desc, "required": params, "optional": obj{}}
	}
	commands := obj{"device.health": spec("Read the display host's actual model, Android version, API level and request ID.", obj{}),
		"display.show_image": spec("Display a JPEG supplied inline as base64. Up to 192 KiB, 4 megapixels.", obj{"jpeg_base64": obj{"type": "string"}})}
	{
		commands["display.show_url"] = spec("Fetch a public HTTPS image directly on TV; query device.health for completion.", obj{"url": obj{"type": "string"}})
		commands["display.show_url"].(obj)["optional"] = obj{"fallback_url": obj{"type": "string", "description": "Optional second public image of the same subject on another host"}}
		commands["video.play_url"] = spec("Play a public HTTPS MP4 up to 32 MiB; background queues for remote confirmation. Poll video.status using the playback_id.", obj{"url": obj{"type": "string"}})
		commands["video.status"] = spec("Read latest playback_id and state: queued, downloading, preparing, playing, paused, completed, stopped or failed.", obj{})
		commands["speaker.say"] = spec("Speak a short Chinese phrase on this television.", obj{"text": obj{"type": "string", "maxLength": 80}})
	}
	addFamilyCommands(commands)
	name := p.Name
	if name == "" {
		name = "客厅小米电视" // Existing enrollments without a name retain their identity.
	}
	model, version := os.Getenv("TV_MODEL"), os.Getenv("TV_VERSION")
	if model == "" {
		model = "Android display host"
	}
	if version == "" {
		version = "0.9.2"
	}
	commands, description := x6Description()
	registration := obj{"node_id": p.Node, "display_name": name, "platform": "android", "version": version, "device_family": "homehub", "model_id": model, "is_wakeup_supported": false, "commands_v2": commands, "description": description, "capabilities": obj{"screen": obj{"color": true, "touch": false, "round": false}, "speaker": true}}
	if p.Product != "" {
		registration["product_id"] = p.Product
	}
	if e = l.message(obj{"type": "req", "id": register, "method": "link.register", "params": registration}); e != nil {
		return e
	}

	// Send keepalives independently of user commands.
	registered := make(chan struct{})
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
			return
		case <-registered:
		}
		var missed int
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if l.probe.Load() != l.confirmed.Load() {
					missed++
					if missed >= 2 && time.Now().Unix()-l.lastTraffic.Load() >= 75 {
						fmt.Fprintln(os.Stderr, "VM probe timed out")
						ws.Close()
						return
					}
				} else {
					missed = 0
				}
				if l.message(obj{"method": "link.heartbeat"}) != nil {
					ws.Close()
					return
				}
				{
					n := l.probe.Load() + 1
					if n < 1000000000 {
						n = 1000000000
					}
					l.probe.Store(n)
					body := append(blob(1, []byte("GET")), blob(2, []byte("/identity"))...)
					body = append(body, num(5, 1)...)
					if l.streamFrame(n, 2, body) != nil {
						ws.Close()
						return
					}
				}
				if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					ws.Close()
					return
				}
			}
		}
	}()
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(95 * time.Second)) })
	ws.SetReadDeadline(time.Now().Add(20 * time.Second))
	ready := false
	for {
		items, e := l.read()
		if e != nil {
			return e
		}
		for _, msg := range items {
			id, _ := msg["id"].(string)
			if id == register && msg["method"] == nil {
				if msg["error"] != nil {
					return errors.New("registration rejected")
				}
				if ready {
					continue
				}
				if e = l.message(obj{"method": "link.heartbeat"}); e != nil {
					return e
				}
				ready = true
				close(registered)
				if listener, err := l.chatServer(p.Node, done); err == nil {
					defer listener.Close()
				} else {
					fmt.Fprintln(os.Stderr, "chat listener unavailable")
				}
				postStatus("电视已注册 · 等待链路确认")
				ws.SetReadDeadline(time.Now().Add(95 * time.Second))
				continue
			}
			if msg["event"] == "link.unpaired" || msg["event"] == "node.unpaired" {
				return errors.New("pairing removed")
			}
			if !ready || msg["method"] != "link.invoke" || id == "" {
				continue
			}
			cmd, _ := msg["command"].(string)
			var reply obj
			if _, ok := commands[cmd]; ok {
				if cmd == "speaker.say" {
					params, _ := msg["params"].(map[string]any)
					text, _ := params["text"].(string)
					ttl := 30 * time.Second
					if v, ok := msg["timeout_ms"].(float64); ok && v >= 0 && v < 30000 {
						ttl = time.Duration(v) * time.Millisecond
					}
					end := time.Now().Add(ttl)
					wav, err := l.synthesize(text, end)
					if err != nil {
						if err.Error() == "pairing removed" {
							return err
						}
						if e = l.message(obj{"method": "link.result", "id": id, "ok": false, "error": obj{"code": "tts_failed", "message": "IMPO speech could not be retrieved"}}); e != nil {
							return e
						}
						continue
					}
					msg["timeout_ms"] = time.Until(end).Milliseconds()
					msg["wav"] = wav
				}
				json.NewEncoder(os.Stdout).Encode(msg)
				if !input.Scan() {
					return io.EOF
				}
				if e = json.Unmarshal(input.Bytes(), &reply); e != nil || reply["id"] != id {
					return errors.New("activity response")
				}
			} else {
				reply = obj{"ok": false, "error": obj{"code": "unsupported", "message": "Unknown TV command"}}
			}
			reply["id"] = id
			reply["method"] = "link.result"
			if e = l.message(reply); e != nil {
				return e
			}
		}
	}
}
func main() {
	dns := net.ParseIP(os.Getenv("TV_DNS"))
	if dns != nil {
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, net.JoinHostPort(dns.String(), "53"))
		}}
	}
	if len(os.Args) == 2 && (os.Args[1] == "fetch-image" || os.Args[1] == "fetch-video" || os.Args[1] == "fetch-audio") {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4097))
		if err == nil {
			err = fetchContent(string(raw), os.Stdout, strings.TrimPrefix(os.Args[1], "fetch-"))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	b, e := os.ReadFile("pairing.json")
	var p pairing
	if e != nil || json.Unmarshal(b, &p) != nil || p.Node == "" || p.Access == "" {
		postStatus("等待电视配对")
		return
	}
	u, e := url.Parse(p.API)
	if e != nil || u.Scheme != "https" || u.Host != "gadgets.impo.ai" || p.Host != "gadgets.impo.ai" {
		postStatus("配对服务地址待核对")
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "chat-once" {
		if err := chatOnce(p); err != nil {
			json.NewEncoder(os.Stdout).Encode(obj{"error": err.Error(), "submission_may_be_unknown": true})
		}
		return
	}
	input := bufio.NewScanner(os.Stdin)
	for {
		e = session(&p, input)
		if e != nil && e.Error() == "pairing removed" {
			os.Rename("pairing.json", "pairing.revoked")
			postStatus("设备配对已移除")
			return
		}
		if e != nil {
			detail := e.Error()
			if len(detail) > 200 {
				detail = detail[:200]
			}
			fmt.Fprintln(os.Stderr, "session ended:", detail)
			postStatus("连接中断，正在重连")
		}
		time.Sleep(5 * time.Second)
	}
}
