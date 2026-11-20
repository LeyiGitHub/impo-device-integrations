package phase6

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// MySQL JSON may reformat floating-point values. Keep the original result as
// opaque bytes as well as the searchable legacy object, so Runtime receives
// exactly the bytes covered by ResultSHA256 after an outbox/store round trip.
type mysqlTerminalPayload struct {
	TerminalRecord
	ResultJSONBytes []byte `json:"_result_json_bytes,omitempty"`
}

func marshalTerminalPayload(terminal TerminalRecord) ([]byte, error) {
	stored := mysqlTerminalPayload{TerminalRecord: terminal}
	if terminal.Kind == TerminalKindDeviceTool && len(terminal.ResultJSON) > 0 {
		stored.ResultJSONBytes = bytes.Clone(terminal.ResultJSON)
	}
	return json.Marshal(stored)
}

func unmarshalTerminalPayload(payload []byte, terminal *TerminalRecord) error {
	var stored mysqlTerminalPayload
	if err := json.Unmarshal(payload, &stored); err != nil {
		return err
	}
	if len(stored.ResultJSONBytes) > 0 {
		if !json.Valid(stored.ResultJSONBytes) || (stored.ResultSHA256 != "" && stableHashBytes(stored.ResultJSONBytes) != stored.ResultSHA256) {
			return fmt.Errorf("stored device tool result bytes failed integrity validation")
		}
		stored.ResultJSON = bytes.Clone(stored.ResultJSONBytes)
	}
	*terminal = stored.TerminalRecord
	return nil
}
