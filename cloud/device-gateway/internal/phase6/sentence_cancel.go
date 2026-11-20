package phase6

import "encoding/json"

// EncodeSentencePlanCancel retains the original semantic owner even after its
// dispatch lease expires. A cancel write is not a device CANCELLED observation.
func EncodeSentencePlanCancel(f FrozenSentenceCommand) ([]byte, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	var schedule SentenceDeviceSchedule
	if err := json.Unmarshal([]byte(f.Payload), &schedule); err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Action        string               `json:"action"`
		Event         string               `json:"event"`
		SchemaVersion uint32               `json:"schema_version"`
		CommandID     string               `json:"command_id"`
		CancelID      string               `json:"cancel_id"`
		DeviceBootID  string               `json:"device_boot_id"`
		Owner         SentenceContextOwner `json:"owner"`
		Scope         string               `json:"scope"`
		Reason        string               `json:"reason"`
		PlanID        string               `json:"plan_id"`
	}{"presentation", "cancel", 1, "cancel_" + f.CommandID, "cancel_" + f.CommandID, f.Device.DeviceBootID,
		SentenceContextOwner{f.Device.LogicalSessionID, f.Device.SessionGeneration, f.Device.CoordinatorEpoch}, "PLAN", "CANCELLED", schedule.PlanID})
}
