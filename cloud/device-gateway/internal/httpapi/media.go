package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
	"device-gateway/internal/ws"
)

var (
	errMediaWebSocketUnavailable = errors.New("media websocket is not available")
)

const (
	mediaAudioQueueFrames = 32
	// Tolerate short local Wi-Fi scheduling stalls without adding normal-path
	// latency. The deadline remains bounded; expiry fails only the current
	// output Run and never the Control connection or logical Session.
	mediaWriteTimeout   = 1200 * time.Millisecond
	mediaWindowMinBytes = 4 * 1024
	mediaWindowMaxBytes = 1024 * 1024
	mediaPCMHeaderSize  = 32
)

var mediaPCMMagic = [4]byte{'V', 'P', 'C', 'M'}

type mediaAudioFrame struct {
	inputGeneration uint64
	mediaEpoch      uint64
	audioEpoch      int64
	codec           string
	payload         []byte
}

// handleMedia attaches the data-plane connection to an already authenticated
// control session. It intentionally does not create an Agent session: losing
// media must never take the control plane down with it.
func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	var cookieOK bool
	r, cookieOK = s.withIToyPreviewCookie(w, r)
	if !cookieOK {
		return
	}
	payload, ok := s.authorizeMediaRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
		return
	}
	if payload.SessionKind == itoyPreviewSessionKind &&
		strings.TrimSpace(r.URL.Query().Get(itoyPreviewSessionQuery)) != payload.TokenID {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_itoy_preview_session_id"})
		return
	}
	controlSessionID := strings.TrimSpace(r.URL.Query().Get("control_session_id"))
	mediaEpoch, epochErr := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("media_epoch")), 10, 64)
	if controlSessionID == "" || epochErr != nil || mediaEpoch == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "media_binding_required"})
		return
	}
	session := s.sessionForMedia(payload, controlSessionID)
	if session == nil {
		s.warn(r.Context(), "device_gateway.media.attach_rejected", controlSessionID, map[string]any{
			"reason": "control_session_not_found", "media_epoch": mediaEpoch,
			"device_id": payload.DeviceID, "robot_device_id": payload.RobotDeviceID,
		})
		writeJSON(w, http.StatusConflict, map[string]any{"error": "control_session_not_found"})
		return
	}
	initialWindow := uint64(0)
	if session.param.MediaWindowFlowControl {
		initialWindow, epochErr = strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("receive_window_bytes")), 10, 64)
		if epochErr != nil || initialWindow < mediaWindowMinBytes || initialWindow > mediaWindowMaxBytes {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_media_receive_window"})
			return
		}
	}
	if !session.canAttachMediaEpoch(mediaEpoch) {
		currentEpoch := session.currentMediaEpoch()
		s.warn(r.Context(), "device_gateway.media.attach_rejected", session.ID, map[string]any{
			"reason": "stale_media_epoch", "media_epoch": mediaEpoch,
			"current_media_epoch": currentEpoch, "next_media_epoch": nextMediaEpoch(currentEpoch),
		})
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "stale_media_epoch", "current_media_epoch": currentEpoch,
			"next_media_epoch": nextMediaEpoch(currentEpoch),
		})
		return
	}
	conn, err := ws.Accept(w, r)
	if err != nil {
		s.warn(r.Context(), "device_gateway.media.accept_failed", session.ID, map[string]any{"error": err.Error()})
		return
	}
	epoch := session.attachMedia(conn, mediaEpoch, initialWindow)
	if epoch == 0 {
		return
	}
	// Advertisements describe device-local storage/admission, not a remote
	// credit grant. Retain only bounded numbers, never the authenticated URL.
	s.trace(session.Context, "device_gateway.media.receive_capabilities", session.ID,
		mediaReceiveCapabilityFields(r.URL.Query(), epoch, initialWindow))
	session.runMedia(conn, epoch)
}

func mediaReceiveCapabilityFields(query map[string][]string, epoch, initialWindow uint64) map[string]any {
	fields := map[string]any{
		"media_epoch":                  epoch,
		"initial_receive_window_bytes": initialWindow,
		"gateway_admission":            "realtime_pacing",
		"capability_semantics":         "device_advertisement_only",
	}
	limits := map[string]uint64{
		"receive_backpressure_version": 255,
		"packet_window_version":        255,
		"receive_packet_capacity":      4096,
		"receive_packet_window":        4096,
		"receive_packet_slot_bytes":    16 * 1024,
		"receive_pcm_capacity_bytes":   mediaWindowMaxBytes,
		"receive_pcm_window_bytes":     mediaWindowMaxBytes,
	}
	for key, limit := range limits {
		values := query[key]
		if len(values) != 1 {
			continue
		}
		value, err := strconv.ParseUint(values[0], 10, 64)
		if err == nil && value <= limit {
			fields["advertised_"+key] = value
		}
	}
	return fields
}

func nextMediaEpoch(current uint64) uint64 {
	next := current + 1
	if next == 0 {
		return current
	}
	return next
}

// A token's TTL limits admission of new Control connections. Media is a child
// transport of an authenticated Control session, whose lifetime may exceed
// that TTL. Expiry alone must not prevent rebuilding that transport.
func (s *Server) authorizeMediaRequest(r *http.Request) (robot.TokenPayload, bool) {
	if payload, ok := s.authorizeRobotRequest(r); ok {
		return payload, true
	}
	token := robot.BearerToken(r.Header.Get("Authorization"))
	payload, err := robot.VerifyToken(s.config.TokenSigningKey, token, time.Now().UTC())
	if !errors.Is(err, robot.ErrTokenExpired) {
		return robot.TokenPayload{}, false
	}
	payload, err = robot.VerifyTokenAllowExpired(s.config.TokenSigningKey, token, time.Now().UTC())
	if err != nil || payload.SessionKind != "robot-aiui" {
		return robot.TokenPayload{}, false
	}
	session := s.sessionForMedia(payload, r.URL.Query().Get("control_session_id"))
	if session == nil || !session.acceptsExpiredMediaCredential(token) {
		return robot.TokenPayload{}, false
	}
	s.log(session.Context, "device_gateway.media.session_credential_accepted", session.ID, map[string]any{
		"token_expires_unix":  payload.ExpiresAt,
		"authorization_scope": "live_control_session",
	})
	return payload, true
}

func (s *Session) bindMediaControlCredential(token string, conn *ws.Conn, epoch uint64) {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	if token != "" && s.conn == conn && s.controlEpoch == epoch && !s.controlClosing {
		s.mediaControlCredential = sha256.Sum256([]byte(token))
	}
}

func (s *Session) acceptsExpiredMediaCredential(token string) bool {
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	return token != "" && s.Context != nil && s.Context.Err() == nil &&
		s.sessionKind == "robot-aiui" && s.protocol == sessionProtocolAIUI &&
		s.conn != nil && !s.controlClosing &&
		s.mediaControlCredential == sha256.Sum256([]byte(token))
}

func (s *Server) sessionForMedia(payload robot.TokenPayload, controlSessionID string) *Session {
	if s == nil {
		return nil
	}
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	candidate := s.sessions[strings.TrimSpace(controlSessionID)]
	if candidate == nil || candidate.TenantID != payload.TenantID ||
		candidate.ProductID != payload.ProductID || candidate.DeviceID != payload.DeviceID ||
		candidate.RobotDeviceID != payload.RobotDeviceID {
		return nil
	}
	return candidate
}

func (s *Session) canAttachMediaEpoch(epoch uint64) bool {
	if s == nil || epoch == 0 {
		return false
	}
	s.mediaMu.RLock()
	defer s.mediaMu.RUnlock()
	return epoch > s.mediaEpoch
}

func (s *Session) attachMedia(conn *ws.Conn, epoch, initialWindow uint64) uint64 {
	if s == nil || conn == nil {
		return 0
	}
	conn.SetWriteTimeout(mediaWriteTimeout)
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnecting, LinkEpoch: epoch})
	syncPayload, err := json.Marshal(map[string]any{
		"action": "media_sync", "control_session_id": s.ID, "media_epoch": epoch,
		"initial_window_bytes": initialWindow,
	})
	if err != nil {
		return 0
	}
	s.mediaMu.Lock()
	if epoch <= s.mediaEpoch {
		s.mediaMu.Unlock()
		return 0
	}
	// Complete the Link handshake before publishing mediaConn or waking Output
	// waiters. Otherwise a resumed PCM writer can race ahead of media_sync and
	// the device receives binary audio before it knows the epoch/window.
	if err := conn.WriteText(syncPayload); err != nil {
		s.mediaMu.Unlock()
		s.dispatchCoordinator(voicecoord.Event{
			Kind: voicecoord.EventMediaDisconnected, LinkEpoch: epoch, Reason: "handshake_write_failed",
		})
		s.server.warn(s.Context, "device_gateway.media.sync_write_failed", s.ID, map[string]any{
			"media_epoch": epoch, "error": err.Error(),
		})
		_ = conn.Shutdown()
		return 0
	}
	previous := s.mediaConn
	if previous != nil && previous != conn {
		if s.retiredMedia == nil {
			s.retiredMedia = make(map[*ws.Conn]struct{})
		}
		s.retiredMedia[previous] = struct{}{}
	}
	s.mediaEpoch = epoch
	s.mediaConn = conn
	s.mediaWindowCapacity = initialWindow
	s.mediaWindowAvailable = initialWindow
	s.mediaWindowUpdateSeq = 0
	s.mediaWindowConsumedBytes = 0
	s.mediaMu.Unlock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnected, LinkEpoch: epoch})
	s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool { return d.device.MediaEpoch < epoch })
	if previous != nil && previous != conn {
		// A replacement may have lost part of an in-flight PCM stream. Retire the
		// old epoch locally, but do not actively close the device socket; the
		// client owns transport teardown and may still be draining it.
		s.noteMediaUnavailable("media_connection_replaced")
		s.server.warn(s.Context, "device_gateway.media.connection_retired", s.ID, map[string]any{
			"previous_media_epoch": epoch - 1, "media_epoch": epoch,
		})
	}
	if audioEpoch, resumed := s.resumeContinuousAgentAudioAfterMediaRecovery("media_connected"); resumed {
		if s.currentGroupModeActive() {
			s.disarmFollowupIdle()
		} else {
			s.armFollowupIdle(audioEpoch, "media_connected")
		}
	}
	s.server.log(s.Context, "device_gateway.media.connected", s.ID, map[string]any{"media_epoch": epoch})
	return epoch
}

func (s *Session) runMedia(conn *ws.Conn, epoch uint64) {
	defer s.detachMedia(conn, "peer_closed")
	// Upgraded HTTP connections belong to this loop. The HTTP server will not
	// close them after EOF; release the socket even when a newer Media replaced it.
	defer conn.Close()
	pingInterval, readTimeout := s.webSocketLivenessSettings()
	if err := conn.SetReadTimeout(readTimeout); err != nil {
		s.server.warn(s.Context, "device_gateway.media.read_deadline_failed", s.ID, map[string]any{
			"error": err.Error(), "media_epoch": epoch,
		})
		return
	}
	heartbeatDone := make(chan struct{})
	heartbeatStop := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		s.runWebSocketHeartbeat(conn, pingInterval, heartbeatStop)
	}()
	defer func() {
		close(heartbeatStop)
		<-heartbeatDone
	}()
	s.startMediaAudioForwarder()
	for {
		messageType, data, err := conn.Read()
		if err != nil {
			s.server.warn(s.Context, "device_gateway.media.read_closed", s.ID, map[string]any{"error": err.Error()})
			return
		}
		s.server.twins.UpdateLastSeen(s.TenantID, s.DeviceID, time.Now().UTC())
		switch messageType {
		case ws.MessageBinary:
			s.enqueueMediaAudio(epoch, data)
		case ws.MessageText:
			s.handleMediaText(data)
		}
	}
}

func (s *Session) startMediaAudioForwarder() {
	if s == nil {
		return
	}
	s.mediaAudioOnce.Do(func() {
		s.mediaAudioQueue = make(chan mediaAudioFrame, mediaAudioQueueFrames)
		go s.runMediaAudioForwarder()
	})
}

func (s *Session) enqueueMediaAudio(epoch uint64, data []byte) {
	if s == nil || epoch == 0 || len(data) == 0 {
		return
	}
	s.startMediaAudioForwarder()
	s.mediaMu.RLock()
	currentMediaEpoch := s.mediaEpoch
	connected := s.mediaConn != nil
	s.mediaMu.RUnlock()
	if epoch != currentMediaEpoch || !connected {
		return
	}
	if s.protocol == sessionProtocolXiaozhi {
		s.handleBinary(data)
		return
	}
	s.debugInputMu.RLock()
	defer s.debugInputMu.RUnlock()
	if s.debugVoiceBlocked() {
		return
	}
	inputGeneration := s.debugInputGeneration.Load()
	codec, pcm, ok := s.decodeBinaryAudio(data)
	if !ok {
		return
	}
	// Owner enrollment deliberately suspends the normal Agent audio stream by
	// clearing audioAwaiting. Route its microphone PCM before applying that
	// normal-dialogue admission gate; otherwise every real Media-WebSocket
	// frame is discarded even though direct unit calls to the enrollment
	// collector succeed.
	if s.routeOwnerAudioEnrollmentPCM(pcm) {
		return
	}
	// Reachy uses this separate Media-WebSocket entry, not handlePCM.
	// Quiet PCM must reach KWS before VAD/ASR admission and idle observation.
	pcm = s.routePhase6QuietPCM(pcm)
	if len(pcm) == 0 {
		return
	}
	s.agentStateMu.Lock()
	audioEpoch, awaitingAudio := s.audioEpoch, s.audioAwaiting
	s.agentStateMu.Unlock()
	if !awaitingAudio {
		return
	}
	// VAD and local audio evidence are latency-critical and independent from
	// the Agent/Speech Identity transport. Observe them on the media reader
	// before the bounded downstream handoff so a blocked gRPC Send can never
	// prevent physical playback interruption.
	s.observePCM(codec, len(data), pcm)
	frame := mediaAudioFrame{inputGeneration: inputGeneration, mediaEpoch: epoch, audioEpoch: audioEpoch, codec: codec, payload: append([]byte(nil), pcm...)}
	select {
	case s.mediaAudioQueue <- frame:
		return
	default:
	}

	// Microphone data is realtime, not durable. The Agent bridge retires a
	// blocked stream within 200 ms; this larger bounded queue absorbs recovery
	// scheduling without delaying local VAD or growing without limit.
	select {
	case <-s.mediaAudioQueue:
	default:
	}
	select {
	case s.mediaAudioQueue <- frame:
	default:
	}
	if dropped := s.mediaAudioDropped.Add(1); dropped == 1 || dropped%50 == 0 {
		s.server.warn(s.Context, "device_gateway.media.audio_frame_dropped", s.ID, map[string]any{
			"media_epoch": epoch, "dropped_frames": dropped,
		})
	}
}

func (s *Session) runMediaAudioForwarder() {
	var sessionDone <-chan struct{}
	if s.Context != nil {
		sessionDone = s.Context.Done()
	}
	for {
		select {
		case <-sessionDone:
			return
		case frame := <-s.mediaAudioQueue:
			s.mediaMu.RLock()
			currentEpoch := s.mediaEpoch
			connected := s.mediaConn != nil
			s.mediaMu.RUnlock()
			s.agentStateMu.Lock()
			currentAudioEpoch := s.audioEpoch
			awaitingAudio := s.audioAwaiting
			s.agentStateMu.Unlock()
			if frame.mediaEpoch != currentEpoch || frame.audioEpoch != currentAudioEpoch || !connected || !awaitingAudio {
				continue
			}
			s.phase6PCMMu.Lock()
			// ASR remains continuous during quiet; only response admission is gated.
			for len(frame.payload) > 0 {
				if s.debugVoiceBlocked() || frame.inputGeneration != s.debugInputGeneration.Load() {
					break
				}
				n := min(len(frame.payload), 2560)
				s.forwardPCMToAgent(frame.codec, frame.payload[:n])
				frame.payload = frame.payload[n:]
			}
			s.phase6PCMMu.Unlock()
		}
	}
}

func (s *Session) handleMediaText(data []byte) {
	action, err := robot.DecodeAIUIAction(data)
	if err != nil {
		s.server.warn(s.Context, "device_gateway.media.control_rejected", s.ID, map[string]any{"error": errorText(err)})
		return
	}
	action.Transport = "media"
	switch {
	case strings.EqualFold(action.Action, "playback"):
		if s.param.PlaybackFeedbackControl {
			s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
				"delivery_id": action.DeliveryID, "reason": "control_transport_required", "transport": action.Transport,
			})
			return
		}
		s.mediaMu.RLock()
		currentEpoch := s.mediaEpoch
		s.mediaMu.RUnlock()
		if action.MediaEpoch == 0 || action.MediaEpoch != currentEpoch {
			s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
				"delivery_id": action.DeliveryID, "reason": "stale_media_epoch",
				"media_epoch": action.MediaEpoch, "current_media_epoch": currentEpoch,
			})
			return
		}
		s.handleRobotPlayback(action)
	case strings.EqualFold(action.Action, "player_health"):
		s.handlePlayerHealth(action)
	case strings.EqualFold(action.Action, "media_window_update"):
		s.handleMediaWindowUpdate(action)
	default:
		s.server.warn(s.Context, "device_gateway.media.control_rejected", s.ID, map[string]any{
			"error": "unsupported_media_control",
		})
	}
}

func (s *Session) handleMediaWindowUpdate(action robot.AIUIAction) {
	if s == nil || !s.param.MediaWindowFlowControl ||
		strings.TrimSpace(action.ControlSessionID) != s.ID || action.MediaEpoch == 0 ||
		action.WindowUpdateSeq == 0 {
		return
	}
	s.mediaMu.Lock()
	if action.MediaEpoch != s.mediaEpoch || s.mediaConn == nil {
		currentEpoch := s.mediaEpoch
		s.mediaMu.Unlock()
		s.server.log(s.Context, "device_gateway.media.window_stale", s.ID, map[string]any{
			"media_epoch": action.MediaEpoch, "current_media_epoch": currentEpoch,
			"window_update_seq": action.WindowUpdateSeq,
		})
		return
	}
	window := mediaReceiveWindow{
		Capacity:      s.mediaWindowCapacity,
		Available:     s.mediaWindowAvailable,
		UpdateSeq:     s.mediaWindowUpdateSeq,
		ConsumedBytes: s.mediaWindowConsumedBytes,
	}
	next, accepted, rejection := applyMediaWindowUpdate(window, mediaReceiveWindowUpdate{
		UpdateSeq:       action.WindowUpdateSeq,
		ConsumedBytes:   action.ConsumedBytesTotal,
		AvailableWindow: action.AvailableWindowBytes,
	})
	if !accepted {
		s.mediaMu.Unlock()
		if rejection != "duplicate_or_out_of_order" {
			s.server.warn(s.Context, "device_gateway.media.window_rejected", s.ID, map[string]any{
				"reason": rejection, "available_window_bytes": action.AvailableWindowBytes,
				"window_capacity_bytes": window.Capacity, "window_update_seq": action.WindowUpdateSeq,
				"consumed_bytes_total":          action.ConsumedBytesTotal,
				"previous_consumed_bytes_total": window.ConsumedBytes,
			})
		}
		return
	}
	s.mediaWindowAvailable = next.Available
	s.mediaWindowConsumedBytes = next.ConsumedBytes
	s.mediaWindowUpdateSeq = next.UpdateSeq
	diagnostic := phase6MediaDisconnectDiagnostic(action.DisconnectDiagnostic)
	diagnosticID, _ := strconv.ParseUint(robot.StringFromAny(diagnostic["diagnostic_id"]), 10, 64)
	reportDiagnostic := diagnosticID > s.mediaDisconnectDiagnosticID
	if reportDiagnostic {
		s.mediaDisconnectDiagnosticID = diagnosticID
	}
	s.mediaMu.Unlock()
	if reportDiagnostic {
		diagnostic["media_epoch"] = action.MediaEpoch
		s.server.trace(s.Context, "device_gateway.media.disconnect_diagnostic", s.ID, diagnostic)
	}
	s.server.trace(s.Context, "device_gateway.media.window_updated", s.ID, map[string]any{
		"media_epoch": action.MediaEpoch, "window_update_seq": action.WindowUpdateSeq,
		"playback_generation": action.PlaybackGeneration, "consumed_seq": action.ConsumedSeq,
		"buffered_ms": action.BufferedMS, "available_window_bytes": action.AvailableWindowBytes,
		"consumed_bytes_total": action.ConsumedBytesTotal, "admission": "telemetry_only",
	})
}

type mediaReceiveWindow struct {
	Capacity      uint64
	Available     uint64
	UpdateSeq     uint64
	ConsumedBytes uint64
}

type mediaReceiveWindowUpdate struct {
	UpdateSeq       uint64
	ConsumedBytes   uint64
	AvailableWindow uint64
}

// applyMediaWindowUpdate stores the device's latest absolute buffer snapshot
// for diagnostics only. PCM admission is bounded locally by the egress queue,
// WebSocket write deadline and real-time pacing; a lost or inconsistent device
// window report must never block a later Output or Turn.
func applyMediaWindowUpdate(current mediaReceiveWindow, update mediaReceiveWindowUpdate) (mediaReceiveWindow, bool, string) {
	if update.UpdateSeq == 0 || update.UpdateSeq <= current.UpdateSeq {
		return current, false, "duplicate_or_out_of_order"
	}
	if current.Capacity == 0 || current.Available > current.Capacity || update.AvailableWindow > current.Capacity {
		return current, false, "invalid_absolute_window"
	}
	if update.ConsumedBytes < current.ConsumedBytes {
		return current, false, "consumed_bytes_regressed"
	}
	current.Available = update.AvailableWindow
	current.ConsumedBytes = update.ConsumedBytes
	current.UpdateSeq = update.UpdateSeq
	return current, true, ""
}

// recordMediaWindowWrite keeps the negotiated window useful as telemetry
// without turning it into a second remote acknowledgement protocol. It is
// called only after a PCM frame was written successfully and never waits.
func (s *Session) recordMediaWindowWrite(bytes int) {
	if s == nil || !s.param.MediaWindowFlowControl || bytes <= 0 {
		return
	}
	s.mediaMu.Lock()
	written := uint64(bytes)
	if written >= s.mediaWindowAvailable {
		s.mediaWindowAvailable = 0
	} else {
		s.mediaWindowAvailable -= written
	}
	s.mediaMu.Unlock()
}

func (s *Session) handlePlayerHealth(action robot.AIUIAction) {
	if s == nil || strings.TrimSpace(action.ControlSessionID) != s.ID || action.MediaEpoch == 0 {
		return
	}
	s.mediaMu.RLock()
	currentEpoch := s.mediaEpoch
	if action.MediaEpoch != currentEpoch {
		s.mediaMu.RUnlock()
		s.server.warn(s.Context, "device_gateway.player.health_stale", s.ID, map[string]any{
			"media_epoch": action.MediaEpoch, "current_media_epoch": currentEpoch,
		})
		return
	}
	connected := s.mediaConn != nil
	s.mediaMu.RUnlock()
	s.server.log(s.Context, "device_gateway.player.health", s.ID, map[string]any{
		"media_epoch": action.MediaEpoch, "player_state": action.PlayerState,
		"connected": connected, "telemetry_only": true,
		"delivery_id": action.DeliveryID, "playback_generation": action.PlaybackGeneration,
		"device_reason_code":     strings.TrimSpace(action.ReasonCode),
		"device_reason_reported": strings.TrimSpace(action.ReasonCode) != "",
		"device_error_code":      strings.TrimSpace(action.ErrorCode), "device_error_message": strings.TrimSpace(action.ErrorMessage),
		"failure_reason_missing": strings.EqualFold(strings.TrimSpace(action.PlayerState), "recovering") &&
			strings.TrimSpace(action.ReasonCode) == "" && strings.TrimSpace(action.ErrorCode) == "" && strings.TrimSpace(action.ErrorMessage) == "",
		"buffered_ms": action.BufferedMS, "consumed_seq": action.ConsumedSeq,
		"consumed_bytes_total": action.ConsumedBytesTotal, "available_window_bytes": action.AvailableWindowBytes,
		"occurred_unix_ms": action.OccurredUnixMS,
	})
}

func errorText(err error) string {
	if err == nil {
		return "unsupported_media_control"
	}
	return err.Error()
}

func (s *Session) detachMedia(conn *ws.Conn, reason string) {
	if s == nil || conn == nil {
		return
	}
	s.mediaMu.Lock()
	if s.mediaConn != conn {
		delete(s.retiredMedia, conn)
		s.mediaMu.Unlock()
		return
	}
	s.mediaConn = nil
	s.mediaWindowAvailable = 0
	s.mediaMu.Unlock()
	s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool { return d.media == conn })
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaDisconnected, LinkEpoch: s.currentMediaEpoch(), Reason: reason})
	s.noteMediaUnavailable(reason)
}

// invalidateMediaAfterWriteFailure atomically retires only the connection that
// actually failed. A concurrent replacement may already own mediaConn; in that
// case the stale writer is closed without touching the new Media epoch.
//
// A WebSocket data write can time out after its frame header or part of its
// payload reached the peer. The byte stream is no longer frame-aligned after
// that point, so keeping the socket alive is unsafe. Media is an independently
// replaceable data plane: hard-close it and preserve Control plus Session.
func (s *Session) invalidateMediaAfterWriteFailure(conn *ws.Conn, cause error) {
	if s == nil || conn == nil || cause == nil {
		return
	}
	s.mediaMu.Lock()
	if s.mediaConn != conn {
		delete(s.retiredMedia, conn)
		s.mediaMu.Unlock()
		_ = conn.Close()
		return
	}
	s.mediaConn = nil
	s.mediaWindowAvailable = 0
	epoch := s.mediaEpoch
	s.mediaMu.Unlock()

	s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool { return d.media == conn })
	// Do not attempt a WebSocket close handshake on a possibly partial frame.
	// Closing the underlying Media socket wakes the device's receive loop and
	// lets it attach the next epoch while Control remains uninterrupted.
	_ = conn.Close()
	s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventMediaDisconnected, LinkEpoch: epoch, Reason: "write_failed",
	})
	s.noteMediaUnavailable("write_failed")
	if s.server != nil {
		s.server.warn(s.Context, "device_gateway.media.write_failed_retired", s.ID, map[string]any{
			"media_epoch": epoch, "error": cause.Error(), "control_preserved": true,
		})
	}
}

// closeMedia is reserved for main control-session teardown and process
// shutdown. Output or player failures never call it.
func (s *Session) closeMedia(reason string) {
	if s == nil {
		return
	}
	s.mediaMu.Lock()
	conn := s.mediaConn
	retired := make([]*ws.Conn, 0, len(s.retiredMedia))
	for retiredConn := range s.retiredMedia {
		retired = append(retired, retiredConn)
	}
	s.mediaConn = nil
	s.mediaWindowAvailable = 0
	s.retiredMedia = nil
	s.mediaMu.Unlock()
	if conn != nil {
		s.noteMediaUnavailable(reason)
		_ = conn.Shutdown()
	}
	for _, retiredConn := range retired {
		if retiredConn != nil && retiredConn != conn {
			_ = retiredConn.Shutdown()
		}
	}
}

func (s *Session) noteMediaUnavailable(reason string) {
	if s == nil {
		return
	}
	var failedDelivery string
	var failedTTS *agentv1.TtsText
	var reportFailure bool
	var cancelled []*agentv1.TtsText
	var deferred *agentv1.RunTerminal
	s.agentStateMu.Lock()
	if active := s.activePCMStream; active != nil {
		failedDelivery = active.deliveryID
		failedTTS = active.tts
		reportFailure = true
		pending := active.pending
		if current := s.pendingTTS[active.deliveryID]; current != nil && current.pcmStreamID == active.streamID && pending == nil {
			pending = current
		}
		if pending != nil {
			pending.pcmStreamFailure = "ROBOT_MEDIA_DISCONNECTED"
			reportFailure = !pending.pcmFailureReported
			pending.pcmFailureReported = true
		}
		cancelled, deferred = s.fencePCMOutputRunLocked(active.tts, pending, "ROBOT_MEDIA_DISCONNECTED")
		s.clearActivePCMStreamLocked(active.deliveryID, active.streamID)
	}
	s.agentStateMu.Unlock()
	if failedTTS != nil && reportFailure {
		s.coordinateOutputTerminal(failedTTS, true, "ROBOT_MEDIA_DISCONNECTED")
		s.sendAgentPlayback(failedTTS, agentv1.PlaybackState_PLAYBACK_FAILED, "ROBOT_MEDIA_DISCONNECTED")
	}
	for _, cancelledTTS := range cancelled {
		s.sendAgentPlayback(cancelledTTS, agentv1.PlaybackState_PLAYBACK_CANCELLED, "OUTPUT_FAILED_TO_SEND")
	}
	if deferred != nil {
		s.enqueueAgentDelivery(agentDelivery{terminal: deferred})
	}
	s.suspendAgentAudioForMediaRecovery(reason)
	s.server.warn(s.Context, "device_gateway.media.disconnected", s.ID, map[string]any{
		"reason": reason, "delivery_id": failedDelivery,
	})
}

func (s *Session) mediaTransportAvailable() bool {
	if s == nil {
		return false
	}
	if !s.mediaWebSocketRequired() {
		return true
	}
	s.mediaMu.RLock()
	connected := s.mediaConn != nil
	s.mediaMu.RUnlock()
	return connected
}

func (s *Session) writeMediaJSON(value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.writeMediaText(payload)
}

// writePCMStreamJSON pins browser/dev-console PCM to one control epoch. A
// physical device has an independent Media epoch and does not use this fence.
func (s *Session) writePCMStreamJSON(value any, expectedControlEpoch uint64) (uint64, error) {
	if s == nil {
		return 0, errMediaWebSocketUnavailable
	}
	if s.mediaWebSocketRequired() {
		return 0, s.writeMediaJSON(value)
	}
	if expectedControlEpoch == 0 {
		return s.writeJSONOnCurrentControl(value)
	}
	ctx := s.Context
	if ctx == nil {
		ctx = context.Background()
	}
	return expectedControlEpoch, s.writeJSONAtControlEpoch(ctx, value, expectedControlEpoch)
}

func (s *Session) writeMediaText(payload []byte) error {
	if s == nil {
		return errMediaWebSocketUnavailable
	}
	s.mediaMu.RLock()
	conn := s.mediaConn
	s.mediaMu.RUnlock()
	if conn != nil {
		err := conn.WriteText(payload)
		if err != nil {
			s.invalidateMediaAfterWriteFailure(conn, err)
		}
		return err
	}
	// The browser console remains a local diagnostic endpoint. Physical devices
	// always advertise media_websocket and therefore never reach this fallback.
	if !s.mediaWebSocketRequired() {
		return s.writeJSON(json.RawMessage(payload))
	}
	return errMediaWebSocketUnavailable
}

func (s *Session) writeMediaBinary(payload []byte) error {
	if s == nil {
		return errMediaWebSocketUnavailable
	}
	s.mediaMu.RLock()
	conn := s.mediaConn
	s.mediaMu.RUnlock()
	if conn != nil {
		err := conn.WriteBinary(payload)
		if err != nil {
			s.invalidateMediaAfterWriteFailure(conn, err)
		}
		return err
	}
	if !s.mediaWebSocketRequired() {
		return s.writeBinary(payload)
	}
	return errMediaWebSocketUnavailable
}

// writeMediaPCMFrame makes every audio chunk self-fencing. A delayed frame
// from an older Media connection or interrupted output can be rejected by the
// device without relying on WebSocket close timing.
func (s *Session) writeMediaPCMFrame(payload []byte, outputGeneration, chunkSeq, expectedControlEpoch uint64) error {
	return s.writeMediaAudioFrame(payload, len(payload), false, outputGeneration, chunkSeq, expectedControlEpoch)
}

func (s *Session) writeMediaAudioFrame(payload []byte, decodedBytes int, compressed bool, outputGeneration, chunkSeq, expectedControlEpoch uint64, sentence ...*sentencePlaybackDeclaration) error {
	if s == nil || len(payload) == 0 || outputGeneration == 0 || chunkSeq == 0 {
		return errors.New("invalid media PCM envelope")
	}
	epoch := s.currentMediaEpoch()
	var declaration *sentencePlaybackDeclaration
	if len(sentence) > 0 {
		declaration = sentence[0]
	}
	if declaration != nil {
		if outputGeneration != declaration.binding.DevicePlaybackGeneration {
			return phase6.ErrSentenceDeviceContext
		}
		epoch = declaration.device.MediaEpoch
	}
	if epoch == 0 {
		if s.mediaWebSocketRequired() {
			return errMediaWebSocketUnavailable
		}
		// Browser/dev-console compatibility path has no separate Media socket,
		// but it still receives the same self-fencing envelope.
		epoch = 1
	}
	headerSize := mediaPCMHeaderSize
	if compressed {
		headerSize += 4
	}
	frame := make([]byte, headerSize+len(payload))
	copy(frame[0:4], mediaPCMMagic[:])
	frame[4] = 1
	if compressed {
		frame[4] = 2
		binary.BigEndian.PutUint32(frame[32:36], uint32(decodedBytes))
	}
	binary.BigEndian.PutUint16(frame[6:8], uint16(headerSize))
	binary.BigEndian.PutUint64(frame[8:16], epoch)
	binary.BigEndian.PutUint64(frame[16:24], outputGeneration)
	binary.BigEndian.PutUint64(frame[24:32], chunkSeq)
	copy(frame[headerSize:], payload)
	if declaration != nil {
		return s.writeSentenceMedia(declaration, frame, true)
	}
	if !s.mediaWebSocketRequired() && expectedControlEpoch != 0 {
		return s.writeBinaryAtControlEpoch(frame, expectedControlEpoch)
	}
	return s.writeMediaBinary(frame)
}

// Only retain fixed scalar diagnostics. Device JSON can contain arbitrary
// extensions, URLs or payloads and must never be forwarded into cloud logs.
func phase6MediaDisconnectDiagnostic(raw map[string]any) map[string]any {
	out := make(map[string]any)
	for _, key := range []string{
		"diagnostic_id", "disconnected_media_epoch", "sequence", "tick_ms",
		"sdk_line", "sdk_errno", "nopoll_line", "nopoll_errno", "read_result", "read_errno",
		"tls_result", "tls_operation", "tls_alert_level", "tls_alert_description",
		"rx_sequence", "rx_age_ms", "held_bytes", "held_ms",
		"tx_control_queued", "tx_data_queued", "tx_pending_bytes", "pong_lost",
	} {
		if n, err := strconv.ParseInt(robot.StringFromAny(raw[key]), 10, 64); err == nil {
			out[key] = n
		}
	}
	return out
}
