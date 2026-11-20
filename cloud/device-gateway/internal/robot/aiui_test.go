package robot

import (
	"encoding/base64"
	"testing"
)

func TestDecodeAIUIActionUsesNestedCustomRID(t *testing.T) {
	action, err := DecodeAIUIAction([]byte(`{
		"action":"start",
		"params":{
			"data_type":"audio",
			"aue":"raw",
			"nlu_properties":{
				"custom":{"rid":"1174405120"}
			}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if action.RID != "1174405120" {
		t.Fatalf("RID = %q, want nested custom rid", action.RID)
	}
	if action.Params.DataType != "audio" || action.Params.AUE != "raw" {
		t.Fatalf("unexpected params: %+v", action.Params)
	}
}

func TestTTSResultFrameIncludesRID(t *testing.T) {
	frame := TTSResultFrame("cid-1", "1174405120", "http://example.test/tts")
	if frame["action"] != "result" {
		t.Fatalf("action = %v", frame["action"])
	}
	if frame["cid"] != "cid-1" || frame["rid"] != "1174405120" {
		t.Fatalf("unexpected ids: %+v", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok {
		t.Fatalf("data is missing: %+v", frame)
	}
	content, _ := data["content"].(string)
	decoded, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		t.Fatal(err)
	}
	if string(decoded) != "http://example.test/tts" {
		t.Fatalf("decoded content = %q", decoded)
	}
}

func TestResourceConfigRefreshFrameCarriesIdempotencyContext(t *testing.T) {
	frame := ResourceConfigRefreshFrame("wake-word:21:wake-1", "wake_word", 21)
	if frame["action"] != "result" || frame["from"] != "pushup" || frame["pushup"] != true {
		t.Fatalf("refresh envelope = %#v", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok {
		t.Fatalf("refresh data = %#v", frame["data"])
	}
	control, ok := data["device_control"].(map[string]any)
	if !ok || control["command"] != "refresh_resources" || control["command_id"] != "wake-word:21:wake-1" ||
		control["resource"] != "wake_word" || control["revision"] != int64(21) {
		t.Fatalf("refresh control = %#v", control)
	}
}

func TestStandbyGuidanceFrameCarriesThemeBannerAndLegacyEnvelope(t *testing.T) {
	frame := StandbyGuidanceFrame([]string{" #唤醒词#，你的梦想是什么 ", "", "#唤醒词#，你的梦想是什么"}, 6000)
	if frame["action"] != "result" || frame["from"] != "pushup" || frame["pushup"] != true {
		t.Fatalf("standby envelope = %#v", frame)
	}
	data := frame["data"].(map[string]any)
	if data["sub"] != "theme" {
		t.Fatalf("standby sub = %#v", data["sub"])
	}
	role := data["mp_guide"].(map[string]any)["role_config"].(map[string]any)
	if role["image_url"] != "" {
		t.Fatalf("legacy role config = %#v", role)
	}
	banner := data["theme"].(map[string]any)["frontend"].(map[string]any)["banner"].(map[string]any)
	if banner["interval_ms"] != 6000 {
		t.Fatalf("standby interval = %#v", banner["interval_ms"])
	}
	resources := banner["resources"].([]map[string]any)
	if len(resources) != 1 || resources[0]["text"] != "#唤醒词#，你的梦想是什么" {
		t.Fatalf("standby resources = %#v", resources)
	}
}

func TestStandbyGuidanceFrameFallsBackToDefaultPrompt(t *testing.T) {
	frame := StandbyGuidanceFrame(nil, 0)
	data := frame["data"].(map[string]any)
	banner := data["theme"].(map[string]any)["frontend"].(map[string]any)["banner"].(map[string]any)
	resources := banner["resources"].([]map[string]any)
	if banner["interval_ms"] != 5000 || len(resources) != 1 || resources[0]["text"] != "#唤醒词#，你的梦想是什么" {
		t.Fatalf("default standby banner = %#v", banner)
	}
}

func TestPlaybackFeedbackProtocolFields(t *testing.T) {
	frame := TTSResultFrameWithDelivery("cid-1", "1174405120", "http://example.test/tts", "delivery-1")
	if frame["delivery_id"] != "delivery-1" {
		t.Fatalf("delivery_id = %v", frame["delivery_id"])
	}
	action, err := DecodeAIUIAction([]byte(`{
		"action":"playback",
		"delivery_id":"delivery-1",
		"state":"completed",
		"reason_code":"",
		"occurred_unix_ms":1784772000123
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if action.DeliveryID != "delivery-1" || action.State != "completed" || action.OccurredUnixMS != 1784772000123 {
		t.Fatalf("unexpected playback action: %+v", action)
	}
}

func TestPlaybackFailureDiagnosticsSupportTopLevelAndNestedFields(t *testing.T) {
	action, err := DecodeAIUIAction([]byte(`{
		"action":"playback","state":"failed","reason_code":"decoder_failed",
		"error_code":-12,"error_message":"pcm decoder rejected frame"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if action.ReasonCode != "decoder_failed" || action.ErrorCode != "-12" || action.ErrorMessage != "pcm decoder rejected frame" {
		t.Fatalf("top-level diagnostics = %+v", action)
	}

	nested, err := DecodeAIUIAction([]byte(`{
		"action":"player_health","player_state":"recovering",
		"data":{"reason_code":"underrun","error_code":"E_BUFFER","message":"buffer drained"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if nested.ReasonCode != "underrun" || nested.ErrorCode != "E_BUFFER" || nested.ErrorMessage != "buffer drained" {
		t.Fatalf("nested diagnostics = %+v", nested)
	}
}

func TestPCMPrewarmFeedbackProtocolFields(t *testing.T) {
	action, err := DecodeAIUIAction([]byte(`{
		"action":"pcm_stream",
		"event":"prewarm",
		"state":"ready",
		"prepare_ms":123
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if action.Event != "prewarm" || action.State != "ready" || action.PrepareMS != 123 {
		t.Fatalf("unexpected PCM prewarm action: %+v", action)
	}
}

func TestIATResultFrameIsNumberedAndNonFinal(t *testing.T) {
	frame := IATResultFrame("cid-1", "1174405120", "停一下", 1)
	if frame["action"] != "result" || frame["cid"] != "cid-1" || frame["rid"] != "1174405120" {
		t.Fatalf("unexpected frame: %+v", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok {
		t.Fatalf("data is missing: %+v", frame)
	}
	if data["sub"] != "iat" || data["is_last"] != false || data["text"] != "停一下" || data["result_id"] != int64(1) {
		t.Fatalf("unexpected IAT data: %+v", data)
	}
}

func TestASRRejectedFrameCarriesRetryableReasonAndInteractionIDs(t *testing.T) {
	frame := ASRRejectedFrame("cid-1", "1174405120", "transcript_quality_rejected")
	if frame["action"] != "vad" || frame["cid"] != "cid-1" || frame["rid"] != "1174405120" {
		t.Fatalf("unexpected frame: %+v", frame)
	}
	if frame["reason"] != "transcript_quality_rejected" || frame["retryable"] != true {
		t.Fatalf("unexpected rejection metadata: %+v", frame)
	}
}

func TestDecodeInteractionParamAdvertisesPCMStreamPlayback(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"playback_feedback_control":true,"pcm_stream_playback":true,"pcm_stream_control":true,"pcm_stream_output_lane":true,"urgent_playback_stop":true,"urgent_playback_duck":true,"media_websocket":true}`))
	param, err := DecodeInteractionParam(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !param.PlaybackFeedback || !param.PlaybackFeedbackControl || !param.PCMStreamPlayback || !param.PCMStreamControl || !param.PCMStreamOutputLane || !param.UrgentPlaybackStop ||
		!param.UrgentPlaybackDuck || !param.MediaWebSocket {
		t.Fatalf("unexpected interaction capabilities: %+v", param)
	}
}

func TestPCMStreamCancelControlFrameCarriesCorrelation(t *testing.T) {
	frame := PCMStreamCancelControlFrame("stream-1", "delivery-1", "barge_in", 42)
	if frame["action"] != "pcm_stream_control" {
		t.Fatalf("unexpected action: %+v", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok || data["event"] != "cancel" || data["stream_id"] != "stream-1" ||
		data["delivery_id"] != "delivery-1" || data["reason_code"] != "barge_in" ||
		data["playback_generation"] != uint64(42) {
		t.Fatalf("unexpected control cancel data: %+v", data)
	}
}

func TestPCMStreamFramesCarryFormatAndCorrelation(t *testing.T) {
	start := PCMStreamStartFrame("cid-1", "rid-1", "stream-1", "delivery-1", 24000, 1, 42, true, true, 3)
	if start["action"] != "pcm_stream" || start["event"] != "start" ||
		start["stream_id"] != "stream-1" || start["delivery_id"] != "delivery-1" ||
		start["playback_generation"] != uint64(42) || start["final_sentence"] != true ||
		start["output_lane"] != uint32(3) {
		t.Fatalf("unexpected PCM start frame: %+v", start)
	}
	format := start["format"].(map[string]any)
	if format["encoding"] != "PCM_S16LE" || format["sample_rate_hz"] != uint32(24000) ||
		format["channel_count"] != uint32(1) || format["bits_per_sample"] != 16 {
		t.Fatalf("unexpected PCM format: %+v", format)
	}
	end := PCMStreamEndFrame("stream-1", "delivery-1", true)
	if end["event"] != "end" || end["stream_id"] != "stream-1" || end["final_sentence"] != true {
		t.Fatalf("unexpected PCM end frame: %+v", end)
	}
	prewarm := PCMStreamPrewarmFrame("cid-1", "rid-1", 24000, 1)
	if prewarm["action"] != "pcm_stream" || prewarm["event"] != "prewarm" ||
		prewarm["cid"] != "cid-1" || prewarm["rid"] != "rid-1" {
		t.Fatalf("unexpected PCM prewarm frame: %+v", prewarm)
	}
	if _, exists := prewarm["stream_id"]; exists {
		t.Fatalf("prewarm reserved a stream: %+v", prewarm)
	}
	if _, exists := prewarm["delivery_id"]; exists {
		t.Fatalf("prewarm reserved a delivery: %+v", prewarm)
	}
	prewarmFormat := prewarm["format"].(map[string]any)
	if prewarmFormat["encoding"] != "PCM_S16LE" || prewarmFormat["sample_rate_hz"] != uint32(24000) ||
		prewarmFormat["channel_count"] != uint32(1) || prewarmFormat["bits_per_sample"] != 16 {
		t.Fatalf("unexpected PCM prewarm format: %+v", prewarmFormat)
	}
}

func TestPCMStreamStartFrameOmitsOutputLaneWithoutCapability(t *testing.T) {
	start := PCMStreamStartFrame("cid-1", "rid-1", "stream-1", "delivery-1", 24000, 1, 42, true, false, 3)
	if _, ok := start["output_lane"]; ok {
		t.Fatalf("legacy PCM start unexpectedly contains output_lane: %+v", start)
	}
}

func TestUrgentPlaybackStopFrameCarriesGenerationFence(t *testing.T) {
	frame := UrgentPlaybackStopFrame("cid-1", "rid-1", "interrupt-1", "pcm_near_field", 43)
	if frame["action"] != "playback_interrupt" || frame["cid"] != "cid-1" || frame["rid"] != "rid-1" {
		t.Fatalf("unexpected urgent stop frame: %+v", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok {
		t.Fatalf("urgent stop data is missing: %+v", frame)
	}
	if data["intent"] != "STOP" || data["interrupt_id"] != "interrupt-1" ||
		data["reason_code"] != "pcm_near_field" || data["playback_generation"] != uint64(43) {
		t.Fatalf("unexpected urgent stop data: %+v", data)
	}
}

func TestUrgentPlaybackDuckFrameIsReversibleAndGenerationScoped(t *testing.T) {
	duck := UrgentPlaybackDuckFrame("cid-1", "rid-1", "candidate-1", "pcm_near_field", 43, true)
	data := duck["data"].(map[string]any)
	if duck["action"] != "playback_interrupt" || data["intent"] != "DUCK" ||
		data["candidate_id"] != "candidate-1" || data["target_playback_generation"] != uint64(43) {
		t.Fatalf("unexpected urgent DUCK frame: %+v", duck)
	}
	unduck := UrgentPlaybackDuckFrame("cid-1", "rid-1", "candidate-1", "confirmation_timeout", 43, false)
	unduckData := unduck["data"].(map[string]any)
	if unduckData["intent"] != "UNDUCK" || unduckData["candidate_id"] != data["candidate_id"] {
		t.Fatalf("unexpected urgent UNDUCK frame: %+v", unduck)
	}
}
