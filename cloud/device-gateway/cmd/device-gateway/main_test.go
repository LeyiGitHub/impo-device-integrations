package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"device-gateway/internal/config"
)

func TestNewLoggerWritesDevLogsToRotatingFileOnlyByDefault(t *testing.T) {
	var stdout bytes.Buffer
	path := filepath.Join(t.TempDir(), "logs", "device-gateway.log")
	logger, logFile, err := newLogger(config.Config{Environment: config.EnvironmentDev, LogLevel: "info"}, &stdout, path)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()

	logger.Info("test.event", map[string]any{"field": "value"})
	if err := logger.Sync(); err != nil {
		t.Fatal(err)
	}

	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if stdout.Len() != 0 || !strings.Contains(string(contents), `"event":"test.event"`) {
		t.Fatalf("expected log event only in file: stdout=%q file=%q", stdout.String(), string(contents))
	}
}

func TestNewLoggerCanMirrorDevLogsToStdout(t *testing.T) {
	t.Setenv("DEVICE_GATEWAY_LOG_MIRROR_STDERR", "true")
	var stdout bytes.Buffer
	path := filepath.Join(t.TempDir(), "logs", "device-gateway.jsonl")
	logger, logFile, err := newLogger(config.Config{Environment: config.EnvironmentDev, LogLevel: "info"}, &stdout, path)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	logger.Info("test.event", nil)
	if !strings.Contains(stdout.String(), `"event":"test.event"`) {
		t.Fatalf("expected mirrored stdout log, got %q", stdout.String())
	}
}

func TestNewLoggerKeepsTestAndProdOnStdoutOnly(t *testing.T) {
	for _, environment := range []string{config.EnvironmentTest, config.EnvironmentProd} {
		t.Run(environment, func(t *testing.T) {
			var stdout bytes.Buffer
			logger, logFile, err := newLogger(config.Config{Environment: environment, LogLevel: "info"}, &stdout, filepath.Join(t.TempDir(), "device-gateway.log"))
			if err != nil {
				t.Fatal(err)
			}
			if logFile != nil {
				t.Fatal("expected no local log file")
			}
			logger.Info("test.event", nil)
			if !strings.Contains(stdout.String(), `"event":"test.event"`) {
				t.Fatalf("expected stdout log, got %q", stdout.String())
			}
		})
	}
}
