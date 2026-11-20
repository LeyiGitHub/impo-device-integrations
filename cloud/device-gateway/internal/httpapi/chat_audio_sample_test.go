package httpapi

import (
	"encoding/binary"
	"testing"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func TestSnapshotChatAudioSampleClipsMultipleUtterancesFromContinuousPCM(t *testing.T) {
	session := &Session{chatAudioPCM: gatewayTestPCMSeconds(8)}
	results := []*agentv1.ASRResult{
		{Words: []*agentv1.WordTiming{{Text: "第一句", StartTimeMs: 1000, EndTimeMs: 1800}}},
		{Words: []*agentv1.WordTiming{{Text: "第二句", StartTimeMs: 3500, EndTimeMs: 4200}}},
		{Words: []*agentv1.WordTiming{{Text: "第三句", StartTimeMs: 6500, EndTimeMs: 7200}}},
	}

	for index, result := range results {
		sample := session.snapshotChatAudioSample(result.GetWords(), result.GetSpeakerWindows())
		if len(sample.PCM) == 0 {
			t.Fatalf("sample %d was not produced", index)
		}
		if sample.DurationMS < 1000 || sample.DurationMS > 1200 {
			t.Fatalf("sample %d duration=%dms, want about 1020ms", index, sample.DurationMS)
		}
		if sample.DurationMS >= 8000 {
			t.Fatalf("sample %d retained the continuous stream", index)
		}
	}
}

func TestSnapshotChatAudioSampleFallsBackToUnarchivedPCM(t *testing.T) {
	session := &Session{chatAudioPCM: gatewayTestPCMSeconds(2)}
	first := session.snapshotChatAudioSample(nil, nil)
	if first.DurationMS != 2000 {
		t.Fatalf("first duration=%dms, want 2000ms", first.DurationMS)
	}
	session.chatAudioPCM = append(session.chatAudioPCM, gatewayTestPCMSeconds(1)...)
	second := session.snapshotChatAudioSample(nil, nil)
	if second.DurationMS != 1000 {
		t.Fatalf("second duration=%dms, want 1000ms", second.DurationMS)
	}
}

func TestSnapshotChatAudioSampleUsesCurrentStreamBaseForTimedOffsets(t *testing.T) {
	session := &Session{chatAudioPCM: gatewayTestPCMSeconds(8), chatAudioOffset: len(gatewayTestPCMSeconds(8))}
	session.chatAudioPCM = append(session.chatAudioPCM, gatewayTestPCMSeconds(3)...)
	session.noteChatAudioStreamStart(len(gatewayTestPCMSeconds(3)))

	result := &agentv1.ASRResult{
		Words: []*agentv1.WordTiming{{Text: "新一句", StartTimeMs: 1000, EndTimeMs: 1800}},
	}
	sample := session.snapshotChatAudioSample(result.GetWords(), result.GetSpeakerWindows())
	if len(sample.PCM) == 0 {
		t.Fatal("sample was not produced")
	}
	if sample.DurationMS < 1000 || sample.DurationMS > 1200 {
		t.Fatalf("duration=%dms, want about 1020ms", sample.DurationMS)
	}
	if session.chatAudioOffset <= len(gatewayTestPCMSeconds(8)) {
		t.Fatalf("chat audio offset did not advance into the current stream: %d", session.chatAudioOffset)
	}
}

func TestCopyChatAudioSampleDoesNotAdvanceArchiveOffset(t *testing.T) {
	session := &Session{chatAudioPCM: gatewayTestPCMSeconds(3), chatAudioOffset: 320}
	result := &agentv1.ASRResult{
		Words: []*agentv1.WordTiming{{Text: "你继续说", StartTimeMs: 1000, EndTimeMs: 1800}},
	}

	sample := session.copyChatAudioSample(result.GetWords(), result.GetSpeakerWindows())
	if len(sample.PCM) == 0 || sample.DurationMS < 1000 || sample.DurationMS > 1200 {
		t.Fatalf("copied sample = %d bytes, %dms", len(sample.PCM), sample.DurationMS)
	}
	if session.chatAudioOffset != 320 {
		t.Fatalf("copy advanced archive offset to %d", session.chatAudioOffset)
	}
	archived := session.snapshotChatAudioSample(result.GetWords(), result.GetSpeakerWindows())
	if string(archived.PCM) != string(sample.PCM) {
		t.Fatal("read-only verification changed the later archived sample")
	}
}

func gatewayTestPCMSeconds(seconds int) []byte {
	pcm := make([]byte, seconds*chatAudioSampleRateHz*chatAudioChannelCount*2)
	for index := 0; index+1 < len(pcm); index += 2 {
		binary.LittleEndian.PutUint16(pcm[index:index+2], uint16(1200))
	}
	return pcm
}
