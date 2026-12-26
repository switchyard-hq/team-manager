package rest

import "net/http"

// MetricsController serves the service's metrics to Prometheus.
type MetricsController struct {
	metrics http.Handler
}

// NewMetricsController returns the controller over metrics, the handler
// that renders the registry.
func NewMetricsController(metrics http.Handler) *MetricsController {
	return &MetricsController{metrics: metrics}
}

// scrape answers GET /metrics. It is internal: Prometheus scrapes each
// replica inside the network, the edge refuses it, and it is not part of
// the API docs.
func (m *MetricsController) scrape(w http.ResponseWriter, r *http.Request) {
	m.metrics.ServeHTTP(w, r)
}
