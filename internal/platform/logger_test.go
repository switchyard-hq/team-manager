package platform

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// newLogger builds a gateway logger that writes to w, so tests can read it.
func newLogger(w io.Writer, level string) *slog.Logger {
	return NewLogger(w, "gateway", "dev", level)
}

func decodeLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), "not JSON: %q", line)
		lines = append(lines, record)
	}
	return lines
}

func TestLogger_AddsServiceAndVersion(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	NewLogger(&buf, "gateway", "1.2.3", "info").Info("started")
	line := decodeLines(t, &buf)[0]
	assert.Equal(t, "gateway", line["service"])
	assert.Equal(t, "1.2.3", line["version"])
	assert.Equal(t, "started", line["msg"])
}

func TestLogger_RedactsSensitiveKeys(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	newLogger(&buf, "info").Info("call",
		"Authorization", "Bearer sk-sy-abc", "api_key", "k", "password", "p",
		"token", "t", "client_secret", "c", "admin_token", "a", "x-api-key", "x",
		"secret_key", "s", "accessToken", "a2", "team", "insights")
	line := decodeLines(t, &buf)[0]
	for _, key := range []string{
		"Authorization", "api_key", "password", "token", "client_secret", "admin_token", "x-api-key", "secret_key",
		"accessToken",
	} {
		assert.Equal(t, redacted, line[key], key)
	}
	assert.Equal(t, "insights", line["team"])
	assert.NotContains(t, buf.String(), "sk-sy-abc")
}

func TestLogger_KeepsTokenCountsAndKeyIDs(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	newLogger(&buf, "info").Info("request",
		"prompt_tokens", 12, "completion_tokens", 34, "max_tokens", 256, "key_id", "key-1")
	line := decodeLines(t, &buf)[0]
	assert.Equal(t, map[string]any{"prompt_tokens": 12.0, "completion_tokens": 34.0, "max_tokens": 256.0},
		map[string]any{
			"prompt_tokens": line["prompt_tokens"], "completion_tokens": line["completion_tokens"],
			"max_tokens": line["max_tokens"],
		})
	assert.Equal(t, "key-1", line["key_id"])
}

func TestLogger_RedactsSecretInsideLoggedStruct(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	config := struct{ Credential Secret }{Credential: Secret("AIza-real")}
	newLogger(&buf, "info").Info("loaded", "config", config)
	assert.NotContains(t, buf.String(), "AIza-real")
	assert.Contains(t, buf.String(), redacted)
}

func TestLogger_RedactsSecretValueUnderAnyKey(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	newLogger(&buf, "info").Info("loaded", "provider_key", Secret("AIza-real"))
	assert.NotContains(t, buf.String(), "AIza-real")
}

func TestLogger_DropsRecordsBelowLevel(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := newLogger(&buf, "warn")
	logger.Info("hidden")
	logger.Warn("shown")
	lines := decodeLines(t, &buf)
	require.Len(t, lines, 1)
	assert.Equal(t, "shown", lines[0]["msg"])
}

func TestParseLevel_DefaultsToInfo(t *testing.T) {
	t.Parallel()
	cases := map[string]slog.Level{
		"debug": slog.LevelDebug, "INFO": slog.LevelInfo, "warn": slog.LevelWarn,
		"error": slog.LevelError, "": slog.LevelInfo, "bogus": slog.LevelInfo,
	}
	for name, want := range cases {
		assert.Equal(t, want, parseLevel(name), name)
	}
}

func TestNewLogger_FansOutToExtraHandlers(t *testing.T) {
	t.Parallel()
	var extra bytes.Buffer
	NewLogger(io.Discard, "gateway", "dev", "info", slog.NewJSONHandler(&extra, nil)).Info("hello")
	assert.Contains(t, extra.String(), "hello")
}

func TestNewLogger_ExtraHandlersSeeRedactedRecordsAtTheLevel(t *testing.T) {
	t.Parallel()
	var extra bytes.Buffer
	logger := NewLogger(io.Discard, "gateway", "dev", "info", slog.NewJSONHandler(&extra, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))
	logger.Debug("too quiet")
	logger.With(slog.String("api_key", "sk-live")).Info("call",
		slog.Group("upstream", slog.String("authorization", "Bearer x"), slog.Int("status", 200)))

	lines := decodeLines(t, &extra)
	require.Len(t, lines, 1, "the logger's level applies to every destination")
	assert.Equal(t, redacted, lines[0]["api_key"])
	assert.Equal(t, map[string]any{"authorization": redacted, "status": float64(200)}, lines[0]["upstream"])
	assert.NotContains(t, extra.String(), "sk-live")
}

func TestLogger_AddsTraceIDInsideSpan(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := newLogger(&buf, "info")
	tracer := sdktrace.NewTracerProvider().Tracer("test")
	ctx, span := tracer.Start(t.Context(), "request")
	logger.InfoContext(ctx, "inside")
	span.End()
	logger.InfoContext(t.Context(), "outside")

	lines := decodeLines(t, &buf)
	require.Len(t, lines, 2)
	assert.Equal(t, span.SpanContext().TraceID().String(), lines[0]["trace_id"])
	assert.Equal(t, span.SpanContext().SpanID().String(), lines[0]["span_id"])
	assert.NotContains(t, lines[1], "trace_id")
}
