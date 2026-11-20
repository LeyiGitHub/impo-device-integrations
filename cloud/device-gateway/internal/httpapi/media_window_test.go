package httpapi

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
)

func TestMediaWindowUpdateIsIdempotentAcrossDuplicateAndLostReports(t *testing.T) {
	window := mediaReceiveWindow{Capacity: 64 * 1024, Available: 16 * 1024}
	first, accepted, reason := applyMediaWindowUpdate(window, mediaReceiveWindowUpdate{
		UpdateSeq: 4, ConsumedBytes: 8 * 1024, AvailableWindow: 24 * 1024,
	})
	if !accepted || reason != "" || first.Available != 24*1024 {
		t.Fatalf("first update = %+v accepted=%v reason=%q", first, accepted, reason)
	}
	duplicate, accepted, reason := applyMediaWindowUpdate(first, mediaReceiveWindowUpdate{
		UpdateSeq: 4, ConsumedBytes: 8 * 1024, AvailableWindow: 24 * 1024,
	})
	if accepted || reason != "duplicate_or_out_of_order" || duplicate != first {
		t.Fatalf("duplicate minted credit: %+v accepted=%v reason=%q", duplicate, accepted, reason)
	}
	// Sequence 5 was lost. The newest absolute snapshot replaces the old one;
	// this state is telemetry and never grants or denies PCM delivery.
	jumped, accepted, reason := applyMediaWindowUpdate(first, mediaReceiveWindowUpdate{
		UpdateSeq: 6, ConsumedBytes: 20 * 1024, AvailableWindow: 36 * 1024,
	})
	if !accepted || reason != "" || jumped.Available != 36*1024 {
		t.Fatalf("cumulative update = %+v accepted=%v reason=%q", jumped, accepted, reason)
	}
}

func TestMediaWindowUpdateCannotOverCreditOrRegress(t *testing.T) {
	window := mediaReceiveWindow{Capacity: 64 * 1024, Available: 60 * 1024, UpdateSeq: 2, ConsumedBytes: 100}
	capped, accepted, reason := applyMediaWindowUpdate(window, mediaReceiveWindowUpdate{
		UpdateSeq: 3, ConsumedBytes: 20 * 1024, AvailableWindow: 64 * 1024,
	})
	if !accepted || reason != "" || capped.Available != capped.Capacity {
		t.Fatalf("credit was not capped: %+v accepted=%v reason=%q", capped, accepted, reason)
	}
	regressed, accepted, reason := applyMediaWindowUpdate(capped, mediaReceiveWindowUpdate{
		UpdateSeq: 4, ConsumedBytes: capped.ConsumedBytes - 1, AvailableWindow: capped.Capacity,
	})
	if accepted || reason != "consumed_bytes_regressed" || regressed != capped {
		t.Fatalf("regressed update mutated window: %+v accepted=%v reason=%q", regressed, accepted, reason)
	}
	invalid, accepted, reason := applyMediaWindowUpdate(capped, mediaReceiveWindowUpdate{
		UpdateSeq: 5, ConsumedBytes: capped.ConsumedBytes, AvailableWindow: capped.Capacity + 1,
	})
	if accepted || reason != "invalid_absolute_window" || invalid != capped {
		t.Fatalf("oversized absolute window was accepted: %+v accepted=%v reason=%q", invalid, accepted, reason)
	}
}

func TestMediaWindowTelemetryCannotBlockOrRemainStuckAfterPlayerReset(t *testing.T) {
	session := &Session{
		param:                    robot.InteractionParam{MediaWindowFlowControl: true},
		mediaWindowCapacity:      64 * 1024,
		mediaWindowAvailable:     960,
		mediaWindowConsumedBytes: 189126,
		mediaWindowUpdateSeq:     49,
	}

	// A successful write consumes only the local telemetry projection. There is
	// no wait and no failure path when this reaches zero.
	session.recordMediaWindowWrite(960)
	if session.mediaWindowAvailable != 0 {
		t.Fatalf("window after write = %d, want 0", session.mediaWindowAvailable)
	}

	// This is the exact production shape that used to deadlock playback: the
	// player reset reports an empty ring and a full absolute window while its
	// cumulative consumed counter does not advance.
	next, accepted, reason := applyMediaWindowUpdate(mediaReceiveWindow{
		Capacity: 64 * 1024, Available: session.mediaWindowAvailable,
		UpdateSeq: 49, ConsumedBytes: 189126,
	}, mediaReceiveWindowUpdate{
		UpdateSeq: 50, ConsumedBytes: 189126, AvailableWindow: 64 * 1024,
	})
	if !accepted || reason != "" || next.Available != 64*1024 {
		t.Fatalf("reset snapshot = %+v accepted=%v reason=%q", next, accepted, reason)
	}
}

func TestZeroMediaWindowTelemetryDoesNotBlockPCMDelivery(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"pcm_stream_output_lane":true,"media_websocket":true,"media_window_flow_control":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")

	controlSessionID, _ := connected["control_session_id"].(string)
	path := "/v1/media?control_session_id=" + url.QueryEscape(controlSessionID) +
		"&media_epoch=1&receive_window_bytes=" + strconv.Itoa(mediaWindowMinBytes)
	media := dialRobotWSPath(t, httpServer.URL, token, path)
	defer media.close()
	expectAction(t, media.readJSON(t), "media_sync")
	media.writeText(t, fmt.Sprintf(
		`{"action":"player_health","control_session_id":%q,"media_epoch":1,"player_state":"idle"}`,
		controlSessionID))

	session := srv.sessionByID(controlSessionID)
	if session == nil {
		t.Fatal("expected active control session")
	}
	session.mediaMu.Lock()
	session.mediaWindowAvailable = 0
	session.mediaMu.Unlock()

	tts := playbackFeedbackTestTTS("delivery-zero-window-telemetry")
	tts.Lane = agentv1.OutputLane_OUTPUT_MAIN
	session.recordAgentTTSPlan(tts)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: tts.GetDeliveryId(), UtteranceId: tts.GetUtteranceId(),
			OutputId: tts.GetOutputId(), SentenceSeq: tts.GetSentenceSeq(),
			AudioEpoch: tts.GetAudioEpoch(), Execution: tts.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	pcm := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: tts.GetDeliveryId(), ChunkSeq: 1, Pcm: pcm,
		}},
	})

	if err := media.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")
	opcode, payload := media.readFrame(t)
	_, _, _, framedPCM := decodeTestMediaPCMEnvelope(t, payload)
	if opcode != 2 || string(framedPCM) != string(pcm) {
		t.Fatalf("PCM at zero telemetry window opcode=%d payload=%v, want %v", opcode, framedPCM, pcm)
	}
}

func TestMediaDisconnectDiagnosticRetainsOnlyNumericFields(t *testing.T) {
	action, err := robot.DecodeAIUIAction([]byte(`{"action":"media_window_update","disconnect_diagnostic":{"diagnostic_id":4,"sdk_line":1122,"sdk_errno":-5,"held_ms":5000,"reason":"arbitrary private text","url":"https://private.invalid","tx_pending_bytes":"secret"}}`))
	if err != nil {
		t.Fatal(err)
	}
	got := phase6MediaDisconnectDiagnostic(action.DisconnectDiagnostic)
	if len(got) != 4 || got["sdk_line"] != int64(1122) || got["sdk_errno"] != int64(-5) || got["held_ms"] != int64(5000) {
		t.Fatalf("unexpected diagnostic: %v", got)
	}
}

func TestMediaDisconnectDiagnosticRetainsTLSFirstFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want map[string]int64
	}{
		{"fatal_alert_read", `{"tls_result":-30592,"tls_operation":1,"tls_alert_level":2,"tls_alert_description":20}`,
			map[string]int64{"tls_result": -30592, "tls_operation": 1, "tls_alert_level": 2, "tls_alert_description": 20}},
		{"network_write_without_alert", `{"tls_result":-78,"tls_operation":2,"tls_alert_level":0,"tls_alert_description":0}`,
			map[string]int64{"tls_result": -78, "tls_operation": 2, "tls_alert_level": 0, "tls_alert_description": 0}},
		{"legacy_firmware", `{"read_result":-1,"read_errno":5}`,
			map[string]int64{"read_result": -1, "read_errno": 5}},
		{"unsafe_values", `{"tls_result":"https://private.invalid/?token=secret","tls_operation":{"secret":"private"},"tls_alert_level":[2],"tls_alert_description":1.5,"private_numeric":42}`,
			map[string]int64{}},
		{"integer_strings_and_overflow", `{"tls_result":"-30592","tls_operation":"2","tls_alert_level":null,"tls_alert_description":"9223372036854775808"}`,
			map[string]int64{"tls_result": -30592, "tls_operation": 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action, err := robot.DecodeAIUIAction([]byte(`{"action":"media_window_update","disconnect_diagnostic":` + tc.raw + `}`))
			if err != nil {
				t.Fatal(err)
			}
			got := phase6MediaDisconnectDiagnostic(action.DisconnectDiagnostic)
			if len(got) != len(tc.want) {
				t.Fatalf("diagnostic = %v, want %v", got, tc.want)
			}
			for key, want := range tc.want {
				if got[key] != want {
					t.Fatalf("diagnostic[%s] = %v, want %d", key, got[key], want)
				}
			}
		})
	}
}

func TestMediaReceiveCapabilitiesCannotLogAuthenticatedURLOrUnboundedValues(t *testing.T) {
	query := url.Values{
		"token": {"private-token"}, "control_session_id": {"private-control"},
		"receive_backpressure_version": {"1"}, "receive_packet_capacity": {"64"},
		"receive_packet_window": {"60"}, "receive_packet_slot_bytes": {"1312"},
		"receive_pcm_capacity_bytes": {"65536"},
		"receive_pcm_window_bytes":   {"9999999999999999999"},
		"packet_window_version":      {"1", "private-string"},
	}
	fields := mediaReceiveCapabilityFields(query, 10, 65536)
	if fields["advertised_receive_backpressure_version"] != uint64(1) ||
		fields["advertised_receive_packet_capacity"] != uint64(64) ||
		fields["gateway_admission"] != "realtime_pacing" ||
		fields["capability_semantics"] != "device_advertisement_only" {
		t.Fatalf("missing bounded capability context: %v", fields)
	}
	for _, key := range []string{"token", "control_session_id", "advertised_receive_pcm_window_bytes", "advertised_packet_window_version"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("unsafe or ambiguous advertisement retained: %s", key)
		}
	}
}
