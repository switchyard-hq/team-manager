package metrics

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/infra/rest"
)

var _ rest.RequestObserver = (*HTTP)(nil)

func TestHTTP_CountsRequestsByRoutePattern(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewRegistry()
	requests := NewHTTP(registry)

	requests.RequestStarted(t.Context())
	requests.RequestStarted(t.Context())
	assert.InDelta(t, 2, testutil.ToFloat64(requests.inflight), 0)
	requests.RequestFinished(t.Context(), "/admin/v1/keys/last-used", http.MethodGet, http.StatusOK, time.Millisecond)
	requests.RequestFinished(t.Context(), "unmatched", http.MethodGet, http.StatusNotFound, time.Millisecond)

	assert.InDelta(t, 0, testutil.ToFloat64(requests.inflight), 0)
	require.NoError(t, testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP switchyard_http_requests_total HTTP requests, by route pattern, method and status.
# TYPE switchyard_http_requests_total counter
switchyard_http_requests_total{method="GET",route="/admin/v1/keys/last-used",status="200"} 1
switchyard_http_requests_total{method="GET",route="unmatched",status="404"} 1
`), "switchyard_http_requests_total"))
}
