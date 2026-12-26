package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func getJSON(t *testing.T, handler http.Handler, path string) (int, map[string]string) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body %q", rec.Body.String())
	return rec.Code, body
}

func TestHealth_LivenessAlwaysOK(t *testing.T) {
	t.Parallel()
	code, body := getJSON(t, NewHealth(func(context.Context) error { return errors.New("db down") }), "/health")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", body["status"])
}

func TestHealth_ReadinessOKWhenCheckPasses(t *testing.T) {
	t.Parallel()
	code, _ := getJSON(t, NewHealth(func(context.Context) error { return nil }), "/ready")
	assert.Equal(t, http.StatusOK, code)
}

func TestHealth_Readiness503WhenCheckFails(t *testing.T) {
	t.Parallel()
	failing := NewHealth(func(context.Context) error { return errors.New("snapshot not loaded") })
	code, body := getJSON(t, failing, "/ready")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "snapshot not loaded", body["error"])
}

func TestHealth_Readiness503AfterSetNotReady(t *testing.T) {
	t.Parallel()
	health := NewHealth(nil)
	health.SetNotReady()
	code, body := getJSON(t, health, "/ready")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "shutting down", body["error"])
}

func TestHealth_UnknownPathReturns404(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	NewHealth(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/other", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
