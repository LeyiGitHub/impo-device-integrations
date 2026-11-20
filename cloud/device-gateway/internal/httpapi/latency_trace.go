package httpapi

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const latencyTracePrefix = "RUN_LATENCY"

func (s *Server) latency(ctx context.Context, phase, stage, sessionID string, fields map[string]any) {
	if s == nil || s.logger == nil {
		return
	}
	phase = latencyToken(phase)
	stage = latencyToken(stage)
	out := s.logFields(ctx, sessionID, fields)
	out["latency_prefix"] = latencyTracePrefix
	out["component"] = "device_gateway"
	out["phase"] = phase
	out["stage"] = stage
	if _, ok := out["duration_ms"]; !ok {
		out["duration_ms"] = 0
	}
	s.logger.InfoContext(ctx, fmt.Sprintf("%s device_gateway %s %s", latencyTracePrefix, phase, stage), out)
}

func latencyToken(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "unknown"
	}
	return strings.NewReplacer(" ", "_", "/", "_", "\\", "_", ".", "_").Replace(value)
}

func durationMS(value time.Duration) float64 {
	return float64(value.Microseconds()) / 1000
}
