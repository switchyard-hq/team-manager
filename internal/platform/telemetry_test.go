package platform

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// otlpServer records the paths OTLP exporters post to.
type otlpServer struct {
	mu    sync.Mutex
	paths []string
}

func (s *otlpServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	s.mu.Lock()
	s.paths = append(s.paths, r.URL.Path)
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (s *otlpServer) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func TestSetupTelemetry_NoopWithoutEndpoints(t *testing.T) {
	t.Parallel()
	telemetry, err := SetupTelemetry(t.Context(), "switchyard", "dev", TelemetryEndpoints{})
	require.NoError(t, err)
	_, span := telemetry.Tracer.Tracer("test").Start(t.Context(), "request")
	defer span.End()
	assert.False(t, span.IsRecording(), "spans cost nothing")
	assert.Nil(t, telemetry.LogHandler)
	require.NoError(t, telemetry.Shutdown(t.Context()))
}

func TestSetupTelemetry_ExportsTracesAndLogs(t *testing.T) {
	t.Parallel()
	collector := &otlpServer{}
	server := httptest.NewServer(collector)
	t.Cleanup(server.Close)

	telemetry, err := SetupTelemetry(t.Context(), "switchyard", "dev", TelemetryEndpoints{
		Traces: server.URL + "/v1/traces", Logs: server.URL + "/otlp/v1/logs",
	})
	require.NoError(t, err)
	ctx, span := telemetry.Tracer.Tracer("test").Start(t.Context(), "request")
	NewLogger(io.Discard, "switchyard", "dev", "info", telemetry.LogHandler).InfoContext(ctx, "hello")
	span.End()
	require.NoError(t, telemetry.Shutdown(t.Context()), "shutdown sends what is buffered")

	assert.ElementsMatch(t, []string{"/v1/traces", "/otlp/v1/logs"}, collector.received())
}

func TestSetupTelemetry_PropagatesW3CTraceContext(t *testing.T) {
	t.Parallel()
	telemetry, err := SetupTelemetry(t.Context(), "switchyard", "dev", TelemetryEndpoints{})
	require.NoError(t, err)
	assert.Contains(t, telemetry.Propagator.Fields(), "traceparent")
}
