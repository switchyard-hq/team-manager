package platform

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"unicode"

	"go.opentelemetry.io/otel/trace"
)

// sensitiveWords are whole words in a key whose values are always redacted.
// Whole words, so "admin_token" is hidden but "prompt_tokens" is not.
func sensitiveWords() []string {
	return []string{"authorization", "apikey", "passwd", "password", "secret", "token"}
}

// NewLogger returns a JSON logger writing to w (stdout in production),
// tagged with service and version. Extra handlers (the OpenTelemetry log
// export) get every record too. Every destination sees the same records:
// filtered by level, with sensitive values redacted. Lines written inside
// a span carry its trace_id and span_id.
func NewLogger(w io.Writer, service, version, level string, extra ...slog.Handler) *slog.Logger {
	var handler slog.Handler = traceHandler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug})}
	if len(extra) > 0 {
		handler = slog.NewMultiHandler(append([]slog.Handler{handler}, extra...)...)
	}
	return slog.New(redactHandler{level: parseLevel(level), next: handler}).With("service", service, "version", version)
}

// redactHandler drops records below level and hides the value of every
// attribute whose key is sensitive, before any destination sees them.
type redactHandler struct {
	level slog.Leveler
	next  slog.Handler
}

func (h redactHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.level.Level() && h.next.Enabled(ctx, level)
}

func (h redactHandler) Handle(ctx context.Context, record slog.Record) error {
	clean := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		clean.AddAttrs(redact(attr))
		return true
	})
	if err := h.next.Handle(ctx, clean); err != nil {
		return fmt.Errorf("log record: %w", err)
	}
	return nil
}

func (h redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		clean[i] = redact(attr)
	}
	return redactHandler{level: h.level, next: h.next.WithAttrs(clean)}
}

func (h redactHandler) WithGroup(name string) slog.Handler {
	return redactHandler{level: h.level, next: h.next.WithGroup(name)}
}

// redact hides attr's value if its key is sensitive, looking inside groups.
func redact(attr slog.Attr) slog.Attr {
	if isSensitiveKey(attr.Key) {
		return slog.String(attr.Key, redacted)
	}
	attr.Value = attr.Value.Resolve()
	if attr.Value.Kind() != slog.KindGroup {
		return attr
	}
	members := attr.Value.Group()
	clean := make([]slog.Attr, len(members))
	for i, member := range members {
		clean[i] = redact(member)
	}
	return slog.Attr{Key: attr.Key, Value: slog.GroupValue(clean...)}
}

// traceHandler adds the trace_id and span_id of the span in the record's
// context, so a log line leads to its trace. (The OpenTelemetry export
// carries them natively.)
type traceHandler struct{ next slog.Handler }

func (h traceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h traceHandler) Handle(ctx context.Context, record slog.Record) error {
	if span := trace.SpanContextFromContext(ctx); span.IsValid() {
		record = record.Clone()
		record.AddAttrs(slog.String("trace_id", span.TraceID().String()), slog.String("span_id", span.SpanID().String()))
	}
	if err := h.next.Handle(ctx, record); err != nil {
		return fmt.Errorf("log record: %w", err)
	}
	return nil
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{h.next.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{h.next.WithGroup(name)}
}

// isSensitiveKey reports whether key contains a sensitive word or "api key".
func isSensitiveKey(key string) bool {
	words := keyWords(key)
	for i, word := range words {
		if slices.Contains(sensitiveWords(), word) || word == "api" && i+1 < len(words) && words[i+1] == "key" {
			return true
		}
	}
	return false
}

// keyWords splits a snake_case, kebab-case or camelCase key into lowercase words.
func keyWords(key string) []string {
	var words []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			words = append(words, strings.ToLower(word.String()))
			word.Reset()
		}
	}
	prevLower := false
	for _, r := range key {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			prevLower = false
			continue
		}
		if unicode.IsUpper(r) && prevLower {
			flush()
		}
		word.WriteRune(r)
		prevLower = unicode.IsLower(r) || unicode.IsDigit(r)
	}
	flush()
	return words
}

// parseLevel parses debug/info/warn/error (any case); default info.
func parseLevel(name string) slog.Level {
	var level slog.Level
	if err := level.UnmarshalText([]byte(name)); err != nil {
		return slog.LevelInfo
	}
	return level
}
