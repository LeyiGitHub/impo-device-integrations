package httpapi

import "encoding/json"

// An MCP transport success is not necessarily an accepted device effect.
func ignoredFeedbackReason(result map[string]any) string {
	structured, _ := result["structuredContent"].(map[string]any)
	if structured == nil {
		if content, ok := result["content"].(string); ok {
			_ = json.Unmarshal([]byte(content), &structured)
		}
	}
	if structured["status"] != "ignored" {
		return ""
	}
	if reason, ok := structured["reason"].(string); ok && reason != "" {
		return reason
	}
	return "device_ignored_feedback"
}
