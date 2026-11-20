package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"device-gateway/internal/robot"
	"device-gateway/internal/ws"
)

// Expiry must gate new Control admission, not recovery of Media attached to
// the same authenticated and still-live Control connection.
func TestMediaRecoversAfterControlCredentialExpires(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	payload, err := robot.VerifyToken(srv.config.TokenSigningKey, issueTokenForTest(t), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	payload.ExpiresAt = time.Now().Add(time.Second).Unix()
	token, err := robot.IssueToken(srv.config.TokenSigningKey, payload)
	if err != nil {
		t.Fatal(err)
	}
	control := dialRobotWS(t, httpServer.URL, token)
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	media.close()
	sessionID := connected["control_session_id"].(string)
	waitForMediaAuthCondition(t, func() bool {
		srv.sessionsMu.RLock()
		session := srv.sessions[sessionID]
		srv.sessionsMu.RUnlock()
		session.mediaMu.RLock()
		defer session.mediaMu.RUnlock()
		return session.mediaConn == nil
	})
	time.Sleep(time.Until(time.Unix(payload.ExpiresAt+1, 0)) + 20*time.Millisecond)
	if _, err := robot.VerifyToken(srv.config.TokenSigningKey, token, time.Now().UTC()); err != robot.ErrTokenExpired {
		t.Fatalf("credential did not expire: %v", err)
	}
	outsideMedia := httptest.NewRequest(http.MethodGet, "/assets/test", nil)
	outsideMedia.Header.Set("Authorization", "Bearer "+token)
	if _, ok := srv.authorizeRobotRequest(outsideMedia); ok {
		t.Fatal("Media recovery authorization leaked to other robot interfaces")
	}
	media = dialBoundMediaWS(t, httpServer.URL, token, connected, 2)
	defer media.close()
	// The same expired credential still cannot open another Control connection.
	req, _ := http.NewRequest(http.MethodGet, httpServer.URL+"/v1/websocket", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired new Control status = %d", response.StatusCode)
	}
	// Another signed token for the same device is not the session credential.
	payload.TokenID = "another-expired-token"
	other, _ := robot.IssueToken(srv.config.TokenSigningKey, payload)
	req, _ = http.NewRequest(http.MethodGet, httpServer.URL+"/v1/media?control_session_id="+url.QueryEscape(sessionID)+"&media_epoch=3", nil)
	req.Header.Set("Authorization", "Bearer "+other)
	response, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("other expired credential status = %d", response.StatusCode)
	}
	control.close()
	waitForMediaAuthCondition(t, func() bool {
		srv.sessionsMu.RLock()
		session := srv.sessions[sessionID]
		srv.sessionsMu.RUnlock()
		return session == nil || session.controlConnection() == nil
	})
	req.Header.Set("Authorization", "Bearer "+token)
	response, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired credential after Control close status = %d", response.StatusCode)
	}
}

func TestExpiredMediaCredentialRequiresLiveOriginalControl(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*Server, *Session, *robot.TokenPayload, *string, *string)
	}{
		{"missing session", func(s *Server, _ *Session, _ *robot.TokenPayload, _ *string, id *string) { *id = "missing" }},
		{"different tenant", func(_ *Server, _ *Session, p *robot.TokenPayload, _ *string, _ *string) { p.TenantID = "another" }},
		{"different product", func(_ *Server, _ *Session, p *robot.TokenPayload, _ *string, _ *string) { p.ProductID = "another" }},
		{"different device", func(_ *Server, _ *Session, p *robot.TokenPayload, _ *string, _ *string) { p.DeviceID = "another" }},
		{"different robot", func(_ *Server, _ *Session, p *robot.TokenPayload, _ *string, _ *string) { p.RobotDeviceID = "another" }},
		{"different token", func(_ *Server, _ *Session, p *robot.TokenPayload, _ *string, _ *string) { p.TokenID = "another" }},
		{"forged signature", func(_ *Server, _ *Session, _ *robot.TokenPayload, key *string, _ *string) { *key = "wrong-key" }},
		{"closed control", func(_ *Server, s *Session, _ *robot.TokenPayload, _ *string, _ *string) { s.conn = nil }},
		{"closing control", func(_ *Server, s *Session, _ *robot.TokenPayload, _ *string, _ *string) { s.controlClosing = true }},
		{"ended session", func(_ *Server, s *Session, _ *robot.TokenPayload, _ *string, _ *string) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			s.Context = ctx
		}},
		{"preview token", func(_ *Server, _ *Session, p *robot.TokenPayload, _ *string, _ *string) {
			p.SessionKind = itoyPreviewSessionKind
		}},
		{"console session", func(_ *Server, s *Session, _ *robot.TokenPayload, _ *string, _ *string) {
			s.sessionKind = "browser-dev-console"
		}},
		{"replaced credential", func(_ *Server, s *Session, _ *robot.TokenPayload, _ *string, _ *string) {
			s.bindMediaControlCredential("replacement", s.conn, s.controlEpoch)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv, _ := newTestHTTPServer(t)
			token := issueExpiredTokenForTest(t)
			payload, err := robot.VerifyTokenAllowExpired(srv.config.TokenSigningKey, token, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			session := &Session{
				Context: context.Background(), ID: "live", TenantID: payload.TenantID,
				ProductID: payload.ProductID, DeviceID: payload.DeviceID, RobotDeviceID: payload.RobotDeviceID,
				sessionKind: "robot-aiui", protocol: sessionProtocolAIUI, conn: &ws.Conn{}, controlEpoch: 1,
			}
			session.bindMediaControlCredential(token, session.conn, 1)
			srv.sessions[session.ID] = session
			before := httptest.NewRequest(http.MethodGet, "/v1/media?control_session_id=live&media_epoch=2", nil)
			before.Header.Set("Authorization", "Bearer "+token)
			if _, ok := srv.authorizeMediaRequest(before); !ok {
				t.Fatal("live original Control fixture was rejected")
			}
			key, id := srv.config.TokenSigningKey, session.ID
			test.mutate(srv, session, &payload, &key, &id)
			token, err = robot.IssueToken(key, payload)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/v1/media?control_session_id="+id+"&media_epoch=2", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			if _, ok := srv.authorizeMediaRequest(req); ok {
				t.Fatal("expired media credential accepted outside its live Control scope")
			}
			delete(srv.sessions, session.ID)
		})
	}
}

func waitForMediaAuthCondition(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("media auth condition timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
