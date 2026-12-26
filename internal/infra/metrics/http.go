package metrics

import (
	"context"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// requestBuckets span a probe (a millisecond) to a large spend report (seconds).
func requestBuckets() []float64 {
	return []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}
}

// HTTP holds the metrics of the requests the service serves, under the same
// names in every Switchyard service. It is the rest package's request
// observer.
type HTTP struct {
	requests *prometheus.CounterVec   // route, method, status
	duration *prometheus.HistogramVec // route, method
	inflight prometheus.Gauge
}

// NewHTTP registers the HTTP request metrics on registry.
func NewHTTP(registry prometheus.Registerer) *HTTP {
	factory := metricFactory{registry}
	inflight := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Name: "inflight_requests", Help: "HTTP requests being served.",
	})
	registry.MustRegister(inflight)
	return &HTTP{
		requests: factory.counter("http_requests_total", "HTTP requests, by route pattern, method and status.",
			"route", "method", "status"),
		duration: factory.histogram("http_request_duration_seconds",
			"HTTP request duration, by route pattern and method.", requestBuckets(), "route", "method"),
		inflight: inflight,
	}
}

// RequestStarted counts a request in flight.
func (h *HTTP) RequestStarted(context.Context) { h.inflight.Inc() }

// RequestFinished counts a request and its duration, with the trace ID as
// an exemplar.
func (h *HTTP) RequestFinished(ctx context.Context, route, method string, status int, elapsed time.Duration) {
	h.inflight.Dec()
	h.requests.WithLabelValues(route, method, strconv.Itoa(status)).Inc()
	observe(ctx, h.duration.WithLabelValues(route, method), elapsed)
}
