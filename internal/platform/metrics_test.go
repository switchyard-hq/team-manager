package platform

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetricsHandler_ExposesExemplars(t *testing.T) {
	t.Parallel()
	registry := NewMetricsRegistry()
	requests := prometheus.NewCounter(prometheus.CounterOpts{Name: "test_requests_total", Help: "Requests."})
	registry.MustRegister(requests)
	exemplars, ok := requests.(prometheus.ExemplarAdder)
	require.True(t, ok)
	exemplars.AddWithExemplar(1, prometheus.Labels{"trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"})

	request := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	request.Header.Set("Accept", "application/openmetrics-text; version=1.0.0")
	recorder := httptest.NewRecorder()
	MetricsHandler(registry).ServeHTTP(recorder, request)

	body, err := io.ReadAll(recorder.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), `test_requests_total 1.0 # {trace_id="4bf92f3577b34da6a3ce929d0e0e4736"} 1.0`)
	assert.Contains(t, string(body), "go_goroutines", "runtime metrics")
}
