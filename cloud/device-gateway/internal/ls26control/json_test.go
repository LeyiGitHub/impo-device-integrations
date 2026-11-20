package ls26control

import "testing"

func TestDecodeStrictRejectsDuplicateKeysAtEveryDepth(t *testing.T) {
	for _, raw := range []string{`{"volume":25,"volume":99}`, `{"v":{"allow":false,"allow":true}}`, `[{"id":"a","\u0069d":"b"}]`, `{"a":1}{"b":2}`} {
		var value any
		if DecodeStrict([]byte(raw), &value) == nil {
			t.Fatal("ambiguous JSON accepted")
		}
	}
	var value struct {
		Volume int `json:"volume"`
	}
	if DecodeStrict([]byte(`{"volume":29}`), &value) != nil || value.Volume != 29 {
		t.Fatal("valid evidence rejected")
	}
}
