package httpapi

import (
	"io"
	"net"
	"testing"
	"time"
)

// ALB can half-close its backend stream. A hijacked connection is no longer
// owned by net/http, so returning from the read loop must close our half too.
func TestMediaPeerEOFFreesSocketAndPreservesControlRecovery(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	token := issueTokenForTest(t)
	control := dialRobotWS(t, httpServer.URL, token)
	defer control.close()
	connected := control.readJSON(t)
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()
	if err := media.conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := media.conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := media.reader.ReadByte(); err != io.EOF {
		t.Fatalf("server retained half-closed Media socket: %v", err)
	}
	id := connected["control_session_id"].(string)
	waitForMediaAuthCondition(t, func() bool {
		session := srv.sessionByID(id)
		if session == nil || session.controlConnection() == nil {
			t.Fatal("Media EOF closed Control")
		}
		session.mediaMu.RLock()
		defer session.mediaMu.RUnlock()
		return session.mediaConn == nil
	})
	recovered := dialBoundMediaWS(t, httpServer.URL, token, connected, 2)
	defer recovered.close()
}
