//go:build cgo

package httpapi

import (
	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/audio"
	"device-gateway/internal/robot"
	"encoding/base64"
	"encoding/binary"
	"net/url"
	"testing"
	"time"
)

func TestOpusStreamCapabilityEncodesAgentPCMAndFlushesFinalFrame(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		name := "complete"
		if cancel {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			srv, httpServer := newTestHTTPServer(t)
			srv.config.DownlinkOpusEnabled = true
			param := base64.StdEncoding.EncodeToString([]byte(
				`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"opus_stream_playback":true,"media_websocket":true}`))
			token := issueTokenForTest(t)
			control := dialRobotWSPath(t, httpServer.URL, token,
				"/v1/interaction?param="+url.QueryEscape(param))
			defer control.close()
			if err := control.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			connected := control.readJSON(t)
			expectAction(t, connected, "connected")
			media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
			defer media.close()
			if err := media.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}

			session := srv.latestSession("tenant_dev", "device_dev")
			if session == nil || !session.useOpusDownlink(24000, 1) {
				t.Fatal("Opus stream capability was not enabled")
			}
			if !session.ensureLogicalVoiceSessionActive("test direct playback") {
				t.Fatal("could not activate logical voice session before test audio")
			}
			session.prewarmDirectPCMPlayback("opus_format_regression")
			prewarm := media.readJSON(t)
			prewarmFormat := prewarm["format"].(map[string]any)
			if prewarm["event"] != "prewarm" || prewarmFormat["sample_rate_hz"] != float64(24000) || prewarmFormat["channel_count"] != float64(1) {
				t.Fatalf("Opus hint does not match actual decoded format: %+v", prewarm)
			}
			tts := playbackFeedbackTestTTS("delivery-opus-stream")
			tts.FinalSentence = true
			session.recordAgentTTSPlan(tts)
			session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
				Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
					DeliveryId: tts.GetDeliveryId(), UtteranceId: tts.GetUtteranceId(),
					OutputId: tts.GetOutputId(), SentenceSeq: tts.GetSentenceSeq(),
					AudioEpoch: tts.GetAudioEpoch(), Execution: tts.GetExecution(),
					Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
				}},
			})
			pcm := make([]byte, 24000*2*35/1000)
			for index := 0; index < len(pcm)/2; index++ {
				binary.LittleEndian.PutUint16(pcm[index*2:], uint16(int16((index%80-40)*200)))
			}
			session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
				Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
					DeliveryId: tts.GetDeliveryId(), ChunkSeq: 1, Pcm: pcm,
				}},
			})

			start := media.readJSON(t)
			expectAction(t, start, "pcm_stream")
			format := start["format"].(map[string]any)
			if format["encoding"] != "OPUS" || format["sample_rate_hz"] != float64(24000) ||
				format["channel_count"] != float64(1) || format["frame_duration_ms"] != float64(20) ||
				format["decoded_bits_per_sample"] != float64(16) {
				t.Fatalf("unexpected Opus format: %+v", format)
			}
			opcode, firstPayload := media.readFrame(t)
			_, generation, firstSeq, firstPacket := decodeOpusTestEnvelope(t, firstPayload)
			if opcode != 2 || generation != tts.GetPlaybackGeneration() || firstSeq != 1 || len(firstPacket) == 0 {
				t.Fatalf("unexpected first Opus frame: opcode=%d generation=%d seq=%d bytes=%d",
					opcode, generation, firstSeq, len(firstPacket))
			}

			if cancel {
				if err := session.deliverPendingPCMStreamEnd(&pendingPCMStreamEnd{tts: tts, streamID: start["stream_id"].(string), cancel: true, reasonCode: "TEST_BARGE_IN"}); err != nil {
					t.Fatal(err)
				}
				terminal := media.readJSON(t) // A binary padded tail here would fail JSON decoding.
				if terminal["event"] != "cancel" {
					t.Fatalf("wanted cancel, got %+v", terminal)
				}
				session.agentStateMu.Lock()
				remaining := session.activePCMStream
				session.agentStateMu.Unlock()
				if remaining != nil {
					t.Fatal("cancel retained encoder")
				}
				return
			}
			session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
				Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
					DeliveryId: tts.GetDeliveryId(), State: agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED,
					TotalChunks: 1,
				}},
			})
			opcode, finalPayload := media.readFrame(t)
			_, _, finalSeq, finalPacket := decodeOpusTestEnvelope(t, finalPayload)
			if opcode != 2 || finalSeq != 2 || len(finalPacket) == 0 {
				t.Fatalf("unexpected final Opus frame: opcode=%d seq=%d bytes=%d", opcode, finalSeq, len(finalPacket))
			}
			end := media.readJSON(t)
			if end["action"] != "pcm_stream" || end["event"] != "end" {
				t.Fatalf("unexpected Opus end: %+v", end)
			}
			eventually(t, func() bool {
				session.agentStateMu.Lock()
				defer session.agentStateMu.Unlock()
				return session.activePCMStream == nil
			})

			decoder, err := audio.NewOpusDecoder(24000, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer decoder.Close()
			for index, packet := range [][]byte{firstPacket, finalPacket} {
				decoded, decodeErr := decoder.Decode(packet)
				if decodeErr != nil {
					t.Fatalf("decode packet %d: %v", index, decodeErr)
				}
				if len(decoded) != 960 {
					t.Fatalf("decoded packet %d bytes=%d, want 960", index, len(decoded))
				}
			}
		})
	}

}

func decodeOpusTestEnvelope(t *testing.T, frame []byte) (uint64, uint64, uint64, []byte) {
	t.Helper()
	if len(frame) < 37 || string(frame[:4]) != "VPCM" || frame[4] != 2 || binary.BigEndian.Uint16(frame[6:8]) != 36 || binary.BigEndian.Uint32(frame[32:36]) != 960 {
		t.Fatal("invalid Opus envelope")
	}
	return binary.BigEndian.Uint64(frame[8:16]), binary.BigEndian.Uint64(frame[16:24]), binary.BigEndian.Uint64(frame[24:32]), frame[36:]
}
func TestOpusDownlinkNegotiation(t *testing.T) {
	srv, _ := newTestHTTPServer(t)
	srv.config.DownlinkOpusEnabled = true
	s := &Session{server: srv, param: robot.InteractionParam{PlaybackFeedback: true, PCMStreamPlayback: true, OpusStreamPlayback: true}}
	if !s.useOpusDownlink(24000, 1) {
		t.Fatal("empty preference must default to opus")
	}
	s.param.DownlinkCodecPreference = "pcm"
	if s.useOpusDownlink(24000, 1) {
		t.Fatal("explicit PCM ignored")
	}
	s.param.DownlinkCodecPreference = "opus"
	s.param.OpusStreamPlayback = false
	if s.useOpusDownlink(24000, 1) {
		t.Fatal("legacy decoder given opus")
	}
	s.param.OpusStreamPlayback = true
	if s.useOpusDownlink(16000, 1) || s.useOpusDownlink(24000, 2) {
		t.Fatal("unsupported format")
	}
	srv.config.DownlinkOpusEnabled = false
	if s.useOpusDownlink(24000, 1) {
		t.Fatal("rollback switch ignored")
	}
}
