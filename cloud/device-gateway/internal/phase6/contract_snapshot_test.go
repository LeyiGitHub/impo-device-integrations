package phase6

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The cutover branch independently used field 8 for a boolean. The merged
// contract keeps the deployed multimodal numbering; both peers must agree.
func TestMergedSpeechWireFieldNumbers(t *testing.T) {
	fields := (&gatewayv1.TtsSynthesisRequest{}).ProtoReflect().Descriptor().Fields()
	for _, tc := range []struct {
		name   protoreflect.Name
		number protoreflect.FieldNumber
		kind   protoreflect.Kind
	}{
		{"output_lane", 8, protoreflect.EnumKind},
		{"final_sentence", 9, protoreflect.BoolKind},
		{"output_id", 10, protoreflect.StringKind},
		{"emoji_expression", 11, protoreflect.MessageKind},
	} {
		f := fields.ByName(tc.name)
		if f == nil || f.Number() != tc.number || f.Kind() != tc.kind {
			t.Fatalf("wire field %s drifted: %v", tc.name, f)
		}
	}
	if !fields.ByName("final_sentence").HasPresence() {
		t.Fatal("legacy absence must remain distinct from explicit continuation")
	}
}

func TestCanonicalWireSnapshotChecksums(t *testing.T) {
	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	lock, err := os.Open(filepath.Join(repoRoot, "api", "gen", "phase6-contracts.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	scanner := bufio.NewScanner(lock)
	checked := 0
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || len(fields[0]) != sha256.Size*2 || !strings.HasSuffix(fields[1], ".go") {
			continue
		}
		content, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(fields[1])))
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(content)
		if actual := hex.EncodeToString(digest[:]); actual != fields[0] {
			t.Fatalf("canonical wire snapshot %s checksum=%s, want %s", fields[1], actual, fields[0])
		}
		checked++
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if checked != 12 {
		t.Fatalf("checked %d canonical wire snapshots, want 12", checked)
	}
}
