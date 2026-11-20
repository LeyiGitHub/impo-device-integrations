package phase6

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Build the actual board parser on the host. This checks wire compatibility,
// not UI execution or physical movement, and never touches device USB/firmware.
func TestSentenceScheduleAgainstFirmwareDecoder(t *testing.T) {
	root := os.Getenv("ARCS_MINI_ROOT")
	if root == "" {
		t.Skip("set ARCS_MINI_ROOT for the real firmware parser")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "decode.c")
	if err := os.WriteFile(source, []byte(`#include "service_presentation_schedule.h"
#include <stdio.h>
int main(void) { char b[8192]; size_t n=fread(b,1,sizeof(b),stdin); ps_schedule_t p;
return presentation_schedule_decode(b,n,&p)==PS_DECODE_OK ? 0 : 1; }
`), 0600); err != nil {
		t.Fatal(err)
	}
	services := filepath.Join(root, "apps/arcs-mini/services")
	cjson := filepath.Join(root, "arcs-sdk/modules/cjson")
	binary := filepath.Join(dir, "decode")
	cc := exec.Command("cc", "-std=c11", "-I", services, "-I", cjson, source, filepath.Join(services, "service_presentation_schedule.c"), filepath.Join(cjson, "cJSON.c"), "-o", binary)
	if b, err := cc.CombinedOutput(); err != nil {
		t.Fatalf("compile parser: %v %s", err, b)
	}
	f, _ := sentenceCombinedFixture(t)
	check := func(payload string, wantOK bool) {
		t.Helper()
		cmd := exec.Command(binary)
		cmd.Stdin = strings.NewReader(payload)
		err := cmd.Run()
		if (err == nil) != wantOK {
			t.Fatalf("firmware decode: %v wantOK=%v", err, wantOK)
		}
	}
	check(f.Payload, true)
	var plan SentenceDeviceSchedule
	if err := json.Unmarshal([]byte(f.Payload), &plan); err != nil {
		t.Fatal(err)
	}
	for i := range plan.Cues {
		plan.Cues[i].HoldMS = 0
		plan.Cues[i].HandoffPolicy = ""
	}
	bad, _ := json.Marshal(plan)
	check(string(bad), false) // reproduces the migration's rejected mixed plan
	legacy := f
	legacy.EncoderRevision = 0
	legacy.Payload = string(bad)
	legacy.Fingerprint = ""
	proof, _ := json.Marshal(legacy)
	legacy.Fingerprint = stableHash(string(proof))
	if err := legacy.validate(); err != nil {
		t.Fatal("historical journal became unreadable", err)
	}
}
