package rest

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/switchyard-hq/go-service-kit/httpapi"
)

func TestWriteInternalError(t *testing.T) {
	t.Parallel()
	left, leave := context.WithCancel(t.Context())
	leave()
	tests := map[string]struct {
		ctx    context.Context //nolint:containedctx // the case is the context
		status int
		logged bool
	}{
		"a failure is logged":            {t.Context(), http.StatusInternalServerError, true},
		"a client that left is no fault": {left, httpapi.StatusClientClosed, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(test.ctx, http.MethodGet, "/", nil)
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			writeInternalError(recorder, request, logger, "load failed", errors.New("db down"))
			assert.Equal(t, test.status, recorder.Code)
			assert.NotContains(t, recorder.Body.String(), "db down")
			assert.Equal(t, test.logged, strings.Contains(logs.String(), "db down"))
		})
	}
}
