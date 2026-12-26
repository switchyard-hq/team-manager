// Package metrics turns what team-manager observes into Prometheus
// metrics. The rest and outboxrelay packages declare small observer
// interfaces; the types here implement them, so nothing outside this
// package imports Prometheus collectors.
package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"
)

// namespace prefixes every metric name. It is the system's name, not the
// service's, so dashboards and alerts read the same names from every service.
const namespace = "switchyard"

// observe records elapsed in seconds, with the trace ID of ctx's span as
// the exemplar when there is one.
func observe(ctx context.Context, observer prometheus.Observer, elapsed time.Duration) {
	span := trace.SpanContextFromContext(ctx)
	if exemplars, ok := observer.(prometheus.ExemplarObserver); ok && span.IsValid() {
		exemplars.ObserveWithExemplar(elapsed.Seconds(), prometheus.Labels{"trace_id": span.TraceID().String()})
		return
	}
	observer.Observe(elapsed.Seconds())
}

// metricFactory builds metrics in the namespace and registers them.
type metricFactory struct{ registry prometheus.Registerer }

func (f metricFactory) counter(name, help string, labels ...string) *prometheus.CounterVec {
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help}, labels)
	f.registry.MustRegister(counter)
	return counter
}

func (f metricFactory) histogram(name, help string, buckets []float64, labels ...string) *prometheus.HistogramVec {
	histogram := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: name, Help: help, Buckets: buckets,
	}, labels)
	f.registry.MustRegister(histogram)
	return histogram
}
