package platform

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAccessLog_LogsRequestFields(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	teapot := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	handler := AccessLog(newLogger(&buf, "info"), "/health")(teapot)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Request-ID", "req-1")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	line := decodeLines(t, &buf)[0]
	assert.Equal(t, "req-1", line["request_id"])
	assert.Equal(t, "POST", line["method"])
	assert.Equal(t, "/v1/chat/completions", line["path"])
	assert.InDelta(t, http.StatusTeapot, line["status"], 0)
	assert.Contains(t, line, "duration_ms")
}

func TestAccessLog_DefaultsStatusTo200(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	handler := AccessLog(newLogger(&buf, "info"))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	assert.InDelta(t, http.StatusOK, decodeLines(t, &buf)[0]["status"], 0)
}

func TestAccessLog_SkipsHealthPaths(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	handler := AccessLog(newLogger(&buf, "info"), "/health", "/ready", "/metrics")(http.NotFoundHandler())
	for _, path := range []string{"/health", "/ready", "/metrics"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	assert.Zero(t, buf.Len(), "health requests were logged: %s", buf.String())
}

func TestStatusRecorder_PassesFlushThrough(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	recorder := &statusRecorder{ResponseWriter: rec}
	recorder.Flush()
	assert.True(t, rec.Flushed)
	assert.Same(t, rec, recorder.Unwrap())
}
