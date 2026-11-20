package phase6

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestGatewayV1LocalDTOsMatchCanonicalFieldShape(t *testing.T) {
	proto := readContractProto(t, "contracts/gateway/v1/gateway_runtime.proto")
	cases := []struct {
		message string
		dto     any
	}{
		{"DeviceCapabilityCard", DeviceCapabilityCard{}},
		{"DeviceCapabilitySnapshot", DeviceCapabilitySnapshotDTO{}},
		{"GatewayTurn", GatewayTurnDTO{}},
		{"SurfaceEvent", SurfaceEventDTO{}},
		{"TtsSynthesisRequest", TtsSynthesisRequestDTO{}},
		{"EmojiExpression", EmojiExpression{}},
		{"TtsSynthesisTerminal", TtsSynthesisTerminalDTO{}},
		{"PlaybackCommand", PlaybackCommandDTO{}},
		{"PlaybackTerminal", PlaybackTerminalDTO{}},
		{"DeviceEffectCommand", DeviceEffectCommandDTO{}},
		{"DeviceEffectTerminal", DeviceEffectTerminalDTO{}},
		{"DeviceToolRequest", DeviceToolRequestDTO{}},
		{"DeviceToolTerminal", DeviceToolTerminalDTO{}},
		{"RuntimeAccepted", RuntimeAcceptedDTO{}},
		{"GatewayRuntimeCommand", GatewayRuntimeCommandDTO{}},
		{"GatewayRuntimeEvent", GatewayRuntimeEventDTO{}},
		{"SubmitPlaybackTerminalRequest", SubmitPlaybackTerminalRequestDTO{}},
		{"SubmitDeviceEffectTerminalRequest", SubmitDeviceEffectTerminalRequestDTO{}},
		{"SubmitDeviceToolTerminalRequest", SubmitDeviceToolTerminalRequestDTO{}},
		{"GetSurfaceStateRequest", GetSurfaceStateRequestDTO{}},
		{"SurfaceStateResponse", SurfaceStateResponseDTO{}},
	}
	for _, tc := range cases {
		t.Run(tc.message, func(t *testing.T) {
			assertContractFields(t, proto, tc.message, contractTags(tc.dto))
		})
	}
}

func TestCommonAndAffectiveDTOsMatchCanonicalFieldShape(t *testing.T) {
	commonProto := readContractProto(t, "contracts/common/v1/common.proto")
	affectiveProto := readContractProto(t, "contracts/affective/v1/affective.proto")
	cases := []struct {
		name    string
		proto   string
		message string
		dto     any
	}{
		{"common RequestContext", commonProto, "RequestContext", RequestContextDTO{}},
		{"common SubjectRef", commonProto, "SubjectRef", SubjectRefDTO{}},
		{"common ContentPart", commonProto, "ContentPart", ContentPartDTO{}},
		{"common RevisionFence", commonProto, "RevisionFence", RevisionFenceDTO{}},
		{"common TerminalFence", commonProto, "TerminalFence", TerminalFenceDTO{}},
		{"affective PresentationIntent", affectiveProto, "PresentationIntent", PresentationIntentDTO{}},
		{"affective ScreenPresentation", affectiveProto, "ScreenPresentation", ScreenPresentationDTO{}},
		{"affective VoicePresentation", affectiveProto, "VoicePresentation", VoicePresentationDTO{}},
		{"affective MotionPresentation", affectiveProto, "MotionPresentation", MotionPresentationDTO{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertContractFields(t, tc.proto, tc.message, contractTags(tc.dto))
		})
	}
}

func TestRuntimeTurnProjectsToCanonicalGatewayTurnShape(t *testing.T) {
	scope := validScope()
	scope.ConversationID = "conversation-1"
	scope.ClientTurnID = "client-turn-1"
	scope.SurfaceID = "surface-1"
	scope.GatewayInstanceID = "gateway-1"
	scope.TenantID = "tenant-1"
	scope.SubjectID = "subject-1"
	capability := FixtureCapability(scope, DeviceClassReachy)
	turn := FinalTurn{
		Scope: scope, AudioEpoch: 12, Revision: 3, SupersedesRevision: 2,
		UtteranceID: "utterance-1", TranscriptID: "transcript-1",
		Text: "final text", ContentSHA256: stableHash("final text"),
		EOUReason: "semantic_eou", ASRModelVersion: "asr-v1", SpeechIdentityVersion: "identity-v2",
		VoiceIdentity: VoiceIdentity{SpeakerID: "speaker-1", Confidence: 0.91},
		ShouldSubmit:  true, Capability: capability,
	}.RuntimeTurn()

	dto := turn.GatewayTurnDTO()
	if dto.FinalTurnID == "" || dto.ConversationID != "conversation-1" || dto.ClientTurnID != "client-turn-1" {
		t.Fatalf("gateway turn identity = %+v, want canonical final/conversation/client turn ids", dto)
	}
	if dto.Modality != "INPUT_MODALITY_VOICE" || len(dto.Input) != 1 || dto.Input[0].Text != "final text" {
		t.Fatalf("gateway turn input = %+v, want voice text content part", dto)
	}
	if dto.InputSHA256 != stableHash("final text") {
		t.Fatalf("input sha = %s, want stable final text hash", dto.InputSHA256)
	}
	if dto.DeviceCapabilitySnapshot.ConnectionEpoch != "2" ||
		dto.DeviceCapabilitySnapshot.Subject.DeviceID != scope.DeviceID ||
		dto.DeviceCapabilitySnapshot.GatewayInstanceID != "gateway-1" {
		t.Fatalf("capability snapshot dto = %+v, want canonical snapshot fields", dto.DeviceCapabilitySnapshot)
	}
	if dto.SurfaceID != "surface-1" {
		t.Fatalf("surface id = %s, want surface-1", dto.SurfaceID)
	}
	if dto.Speech.AudioEpoch != 12 || dto.Speech.FinalRevision != 3 || dto.Speech.SupersedesRevision != 2 ||
		dto.Speech.TranscriptID != "transcript-1" || dto.Speech.SpeakerProfileID != "speaker-1" ||
		dto.Speech.SpeakerConfidence != 0.91 || dto.Speech.EOUReason != "semantic_eou" ||
		dto.Speech.ASRModelVersion != "asr-v1" || dto.Speech.SpeechIdentityVersion != "identity-v2" {
		t.Fatalf("speech evidence dto = %+v, want immutable Speech Identity evidence", dto.Speech)
	}
}

func readContractProto(t *testing.T, rel string) string {
	t.Helper()
	root := strings.TrimSpace(os.Getenv("AGENT_CONTRACTS_ROOT"))
	if root == "" {
		root = "/Users/admin/Projects/Personal/agent-split-temp/agent-contracts"
	}
	content, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("read contract proto %s: %v", rel, err)
	}
	return string(content)
}

func assertContractFields(t *testing.T, proto, message string, got []string) {
	t.Helper()
	want := protoMessageFields(t, proto, message)
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s fields mismatch\ngot:  %v\nwant: %v", message, got, want)
	}
}

func contractTags(value any) []string {
	typ := reflect.TypeOf(value)
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	var fields []string
	for i := 0; i < typ.NumField(); i++ {
		if tag := typ.Field(i).Tag.Get("contract"); tag != "" && tag != "-" {
			fields = append(fields, tag)
		}
	}
	return fields
}

func protoMessageFields(t *testing.T, proto, message string) []string {
	t.Helper()
	body := protoMessageBody(t, proto, message)
	fieldRE := regexp.MustCompile(`(?m)^\s*(?:(?:repeated|optional)\s+)?(?:map<[^>]+>|[.\w]+)\s+([a-z][a-z0-9_]*)\s*=\s*\d+;`)
	matches := fieldRE.FindAllStringSubmatch(body, -1)
	fields := make([]string, 0, len(matches))
	for _, match := range matches {
		fields = append(fields, match[1])
	}
	return fields
}

func protoMessageBody(t *testing.T, proto, message string) string {
	t.Helper()
	startToken := "message " + message + " {"
	start := strings.Index(proto, startToken)
	if start < 0 {
		t.Fatalf("message %s not found", message)
	}
	pos := start + len(startToken)
	depth := 1
	for pos < len(proto) {
		switch proto[pos] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return proto[start+len(startToken) : pos]
			}
		}
		pos++
	}
	t.Fatalf("message %s body is not closed", message)
	return ""
}
