package main

// Maintenance acceptance client. It opens an authenticated Impo chat connection,
// never registers a gadget or replaces the running phone's link-control session.
import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/websocket"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

func chatOnce(p pairing) error {
	var request struct{ Text, Session, Node string }
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
	if err != nil || len(raw) > 65536 || json.Unmarshal(raw, &request) != nil || request.Text == "" || request.Session == "" {
		return errors.New("invalid bounded chat request")
	}
	if time.Now().Unix()-int64(p.Saved) >= 10800 {
		return errors.New("local pairing token may be stale; no token rotation was attempted")
	}
	var result struct {
		List []vm `json:"vm_list"`
	}
	if _, err = api(p, "/fetch_vms", p.Access, nil, &result); err != nil {
		return err
	}
	var target vm
	for _, candidate := range result.List {
		if candidate.Token != "" && (target.Token == "" || candidate.Default) {
			target = candidate
			if candidate.Default {
				break
			}
		}
	}
	if target.ID == "" {
		target.ID = target.Name
	}
	if target.ID == "" {
		return errors.New("no default Impo VM")
	}
	dialer := websocket.Dialer{NetDialTLSContext: dialGateway, HandshakeTimeout: 40 * time.Second}
	ws, _, err := dialer.Dial("wss://"+gatewayTLSName+"/v1/noise?vm_id="+url.QueryEscape(target.ID), http.Header{"Authorization": []string{"Bearer " + target.Token}})
	if err != nil {
		return errors.New("acceptance chat connection failed")
	}
	defer ws.Close()
	ws.SetReadLimit(1 << 20)
	l := link{ws: ws, quiet: true}
	if err = l.handshake(); err != nil {
		return errors.New("acceptance Noise handshake failed")
	}
	ws.SetReadDeadline(time.Now().Add(140 * time.Second))
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(140 * time.Second)) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, err := l.read(); err != nil {
				fmt.Fprintln(os.Stderr, "acceptance reader ended:", fmt.Sprintf("%T", err))
				return
			}
		}
	}()
	pingDone := make(chan struct{})
	defer close(pingDone)
	probe := func() error {
		n := l.probe.Load() + 1
		if n < 1000000000 {
			n = 1000000000
		}
		l.probe.Store(n)
		body := append(blob(1, []byte("GET")), blob(2, []byte("/identity"))...)
		body = append(body, num(5, 1)...)
		return l.streamFrame(n, 2, body)
	}
	if err := probe(); err != nil {
		return errors.New("identity request failed before chat submission")
	}
	readyDeadline := time.Now().Add(30 * time.Second)
	for l.confirmed.Load() == 0 && time.Now().Before(readyDeadline) {
		select {
		case <-done:
			return errors.New("connection ended before chat submission")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if l.confirmed.Load() == 0 {
		return errors.New("identity unconfirmed; no chat submitted")
	}
	fmt.Fprintln(os.Stderr, "acceptance identity confirmed")
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pingDone:
				return
			case <-done:
				return
			case <-ticker.C:
				if probe() != nil {
					return
				}
				if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					return
				}
			}
		}
	}()
	answer, err := l.converse(request.Node, request.Text, request.Session, done)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(obj{"answer": answer, "source": "independent_authenticated_impo_chat", "gadget_registered": false})
}
