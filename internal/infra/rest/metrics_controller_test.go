package rest

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMetricsController_ServesTheRegistryQuietly(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "switchyard_up 1\n")
	})
	handler := NewHandler(slog.New(slog.NewJSONHandler(&logs, nil)), Controllers{Metrics: NewMetricsController(metrics)})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Equal(t, "switchyard_up 1\n", recorder.Body.String())
	assert.Empty(t, logs.String(), "scrapes stay out of the access log")
}
