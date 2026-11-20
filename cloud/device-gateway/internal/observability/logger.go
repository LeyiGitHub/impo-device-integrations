package observability

import (
	"context"
	"io"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type Logger struct {
	logger *zap.Logger
}

type contextKey string

const (
	requestIDKey contextKey = "request_id"
	traceIDKey   contextKey = "trace_id"
)

func New(out io.Writer, configuredLevel ...string) *Logger {
	level := "info"
	if len(configuredLevel) > 0 {
		level = configuredLevel[0]
	}
	minLevel := zap.InfoLevel
	if err := minLevel.Set(strings.ToLower(strings.TrimSpace(level))); err != nil {
		minLevel = zap.InfoLevel
	}
	encoderConfig := zap.NewProductionEncoderConfig()
	encoderConfig.EncodeTime = zapcore.RFC3339NanoTimeEncoder
	encoderConfig.EncodeLevel = zapcore.LowercaseLevelEncoder
	encoderConfig.MessageKey = "event"
	// io.Writer does not promise concurrent Write safety (bytes.Buffer is the
	// common counterexample in tests). Gateway events are emitted from audio,
	// playback, and runtime goroutines, so serialize the sink at the logger
	// boundary rather than relying on each caller to do so.
	core := zapcore.NewCore(zapcore.NewJSONEncoder(encoderConfig), zapcore.Lock(zapcore.AddSync(out)), minLevel)
	return &Logger{logger: zap.New(core, zap.AddCaller(), zap.AddStacktrace(zapcore.ErrorLevel))}
}

func (l *Logger) Info(event string, fields map[string]any) {
	l.InfoContext(context.Background(), event, fields)
}

func (l *Logger) DebugContext(ctx context.Context, event string, fields map[string]any) {
	l.write(ctx, zap.DebugLevel, event, fields)
}

func (l *Logger) InfoContext(ctx context.Context, event string, fields map[string]any) {
	l.write(ctx, zap.InfoLevel, event, fields)
}

func (l *Logger) WarnContext(ctx context.Context, event string, fields map[string]any) {
	l.write(ctx, zap.WarnLevel, event, fields)
}

func (l *Logger) Error(event string, fields map[string]any) {
	l.ErrorContext(context.Background(), event, fields)
}

func (l *Logger) ErrorContext(ctx context.Context, event string, fields map[string]any) {
	l.write(ctx, zap.ErrorLevel, event, fields)
}

func (l *Logger) Sync() error {
	if l == nil || l.logger == nil {
		return nil
	}
	return l.logger.Sync()
}

func WithRequestContext(ctx context.Context, requestID, traceID string) context.Context {
	return context.WithValue(context.WithValue(ctx, requestIDKey, requestID), traceIDKey, traceID)
}

func RequestID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(requestIDKey).(string)
	return value
}

func TraceID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(traceIDKey).(string)
	return value
}

func (l *Logger) write(ctx context.Context, level zapcore.Level, event string, fields map[string]any) {
	if l == nil || l.logger == nil {
		return
	}
	zapFields := make([]zap.Field, 0, len(fields)+2)
	for key, value := range sanitize(fields) {
		zapFields = append(zapFields, zap.Any(key, value))
	}
	if requestID := RequestID(ctx); requestID != "" {
		zapFields = append(zapFields, zap.String("request_id", requestID))
	}
	if traceID := TraceID(ctx); traceID != "" {
		zapFields = append(zapFields, zap.String("trace_id", traceID))
	}
	if checked := l.logger.Check(level, event); checked != nil {
		checked.Write(zapFields...)
	}
}

func sanitize(fields map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range fields {
		lower := strings.ToLower(key)
		switch {
		case strings.Contains(lower, "secret"),
			strings.Contains(lower, "checksum"),
			strings.Contains(lower, "token"),
			strings.Contains(lower, "authorization"),
			strings.Contains(lower, "api_key"),
			strings.Contains(lower, "cookie"),
			strings.Contains(lower, "prompt"),
			strings.Contains(lower, "raw_audio"),
			strings.Contains(lower, "base64"),
			strings.Contains(lower, "body"):
			out[key] = "[redacted]"
		default:
			out[key] = value
		}
	}
	return out
}
