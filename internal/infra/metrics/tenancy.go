// Package metrics turns what team-manager observes into Prometheus
// metrics. The rest and outboxrelay packages declare small observer
// interfaces; the types here implement them, so nothing outside this
// package imports Prometheus collectors.
package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/switchyard-hq/go-service-kit/prometheusmetrics"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Tenancy holds team-manager's own metrics. It wraps the ports the admin
// guard and the outbox relay already use (auditor, producer), so they need
// no changes to be measured.
type Tenancy struct {
	authFailures    prometheus.Counter
	outboxPublished prometheus.Counter
	outboxFailures  prometheus.Counter
}

// NewTenancy registers team-manager's metrics.
func NewTenancy(registry prometheus.Registerer) *Tenancy {
	factory := prometheusmetrics.NewFactory(registry)
	return &Tenancy{
		authFailures: factory.Counter("admin_auth_failures_total",
			"Admin API requests with a missing or wrong admin token.").WithLabelValues(),
		outboxPublished: factory.Counter("outbox_events_published_total",
			"Domain events the outbox relay published to Kafka.").WithLabelValues(),
		outboxFailures: factory.Counter("outbox_publish_failures_total",
			"Outbox batches Kafka did not take; the relay retries them.").WithLabelValues(),
	}
}

// auditor records failed admin logins; postgres.Repository is one.
type auditor interface {
	RecordAuthFailure(ctx context.Context, clientIP string, at time.Time) error
}

// Auditor counts failed admin logins on their way to the audit log.
type Auditor struct {
	next    auditor
	metrics *Tenancy
}

// Auditor wraps next.
func (t *Tenancy) Auditor(next auditor) *Auditor { return &Auditor{next: next, metrics: t} }

// RecordAuthFailure counts the failure, then records it.
func (a *Auditor) RecordAuthFailure(ctx context.Context, clientIP string, at time.Time) error {
	a.metrics.authFailures.Inc()
	return a.next.RecordAuthFailure(ctx, clientIP, at) //nolint:wrapcheck // the wrapped auditor's own error
}

// producer writes records and waits for the broker; *kgo.Client is one.
type producer interface {
	ProduceSync(ctx context.Context, records ...*kgo.Record) kgo.ProduceResults
}

// Producer counts what the outbox relay publishes.
type Producer struct {
	next    producer
	metrics *Tenancy
}

// Producer wraps next.
func (t *Tenancy) Producer(next producer) *Producer { return &Producer{next: next, metrics: t} }

// ProduceSync produces records and counts them, or the failed batch.
func (p *Producer) ProduceSync(ctx context.Context, records ...*kgo.Record) kgo.ProduceResults {
	results := p.next.ProduceSync(ctx, records...)
	if results.FirstErr() != nil {
		p.metrics.outboxFailures.Inc()
	} else {
		p.metrics.outboxPublished.Add(float64(len(records)))
	}
	return results
}
