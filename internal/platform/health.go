package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
)

const (
	keyStatus = "status"
	keyError  = "error"
)

// Health serves /health (alive) and /ready (can take traffic).
type Health struct {
	readyCheck func(context.Context) error
	stopping   atomic.Bool
}

// NewHealth returns a Health; ready (optional) decides readiness.
func NewHealth(ready func(context.Context) error) *Health {
	return &Health{readyCheck: ready}
}

// SetNotReady makes /ready return 503; call it when shutdown begins.
func (h *Health) SetNotReady() { h.stopping.Store(true) }

// ServeHTTP implements http.Handler.
func (h *Health) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/health":
		writeStatus(w, http.StatusOK, map[string]string{keyStatus: "ok"})
	case "/ready":
		h.serveReady(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (h *Health) serveReady(w http.ResponseWriter, r *http.Request) {
	if h.stopping.Load() {
		writeStatus(w, http.StatusServiceUnavailable, map[string]string{keyStatus: "unavailable", keyError: "shutting down"})
		return
	}
	if h.readyCheck != nil {
		if err := h.readyCheck(r.Context()); err != nil {
			writeStatus(w, http.StatusServiceUnavailable, map[string]string{keyStatus: "unavailable", keyError: err.Error()})
			return
		}
	}
	writeStatus(w, http.StatusOK, map[string]string{keyStatus: "ok"})
}

func writeStatus(w http.ResponseWriter, code int, body map[string]string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body) //nolint:errchkjson // only fails if the client left
}
