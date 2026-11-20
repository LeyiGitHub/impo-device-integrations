package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"
)

func TestLoggerCarriesContextAndRedactsSensitiveFields(t *testing.T) {
	var output bytes.Buffer
	logger := New(&output, "info")
	ctx := WithRequestContext(context.Background(), "request-1", "trace-1")
	logger.InfoContext(ctx, "test.event", map[string]any{
		"authorization": "Bearer secret",
		"prompt":        "private prompt",
		"safe_field":    "ok",
	})

	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["request_id"] != "request-1" || record["trace_id"] != "trace-1" {
		t.Fatalf("missing request context: %+v", record)
	}
	if record["authorization"] != "[redacted]" || record["prompt"] != "[redacted]" {
		t.Fatalf("sensitive fields were not redacted: %+v", record)
	}
	if record["safe_field"] != "ok" {
		t.Fatalf("safe field missing: %+v", record)
	}
}

func TestLoggerSerializesConcurrentWritesToGenericWriter(t *testing.T) {
	var output bytes.Buffer
	logger := New(&output, "info")
	const workers = 32
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			logger.Info("test.concurrent", nil)
		}()
	}
	wg.Wait()
	if lines := bytes.Count(output.Bytes(), []byte{'\n'}); lines != workers {
		t.Fatalf("log lines = %d, want %d", lines, workers)
	}
}
