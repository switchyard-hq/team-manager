// Package outboxrelay publishes the outbox to Kafka: it takes the oldest
// unpublished messages from Postgres, produces them, and marks them, again
// and again until stopped. A message is marked only after Kafka has it, so
// none is lost; one may be sent twice if the service dies in between, so
// consumers dedupe by (key, event type, occurred_at) or treat events as
// idempotent.
package outboxrelay

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/switchyard-hq/team-manager/internal/infra/postgres"
)

const (
	// headerEventType names the event in every record's headers, so
	// consumers can route without decoding the payload.
	headerEventType = "event_type"
	defaultInterval = time.Second
	defaultBatch    = 100
)

// outbox hands out queued messages; postgres.Outbox is one.
type outbox interface {
	Relay(ctx context.Context, limit int, publish func(context.Context, []postgres.OutboxMessage) error) (int, error)
}

// producer writes records and waits for the broker; *kgo.Client is one.
type producer interface {
	ProduceSync(ctx context.Context, records ...*kgo.Record) kgo.ProduceResults
}

// Options tune the relay; zero values take the defaults.
type Options struct {
	Interval  time.Duration // pause between checks when the outbox is empty (default 1s)
	BatchSize int           // most messages per transaction (default 100)
}

// Relay moves messages from the outbox to Kafka.
type Relay struct {
	outbox   outbox
	producer producer
	options  Options
	log      *slog.Logger
}

// New returns a relay.
func New(outbox outbox, producer producer, options Options, log *slog.Logger) *Relay {
	if options.Interval <= 0 {
		options.Interval = defaultInterval
	}
	if options.BatchSize <= 0 {
		options.BatchSize = defaultBatch
	}
	return &Relay{outbox: outbox, producer: producer, options: options, log: log}
}

// Run relays until ctx is done. A failure is logged and retried at the next
// tick; what was not published stays queued for the next run.
func (r *Relay) Run(ctx context.Context) {
	ticker := time.NewTicker(r.options.Interval)
	defer ticker.Stop()
	for {
		r.drain(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// drain publishes full batches until the outbox runs short.
func (r *Relay) drain(ctx context.Context) {
	for ctx.Err() == nil {
		published, err := r.outbox.Relay(ctx, r.options.BatchSize, r.publish)
		if err != nil {
			if ctx.Err() == nil {
				r.log.ErrorContext(ctx, "outbox relay failed; retrying at the next tick", slog.Any("error", err))
			}
			return
		}
		if published < r.options.BatchSize {
			return
		}
	}
}

// publish produces a batch, in order, and waits until Kafka has all of it.
func (r *Relay) publish(ctx context.Context, messages []postgres.OutboxMessage) error {
	records := make([]*kgo.Record, 0, len(messages))
	for _, message := range messages {
		records = append(records, &kgo.Record{
			Topic:     message.Topic,
			Key:       []byte(message.Key),
			Value:     message.Payload,
			Timestamp: message.OccurredAt,
			Headers:   []kgo.RecordHeader{{Key: headerEventType, Value: []byte(message.EventType)}},
		})
	}
	if err := r.producer.ProduceSync(ctx, records...).FirstErr(); err != nil {
		return fmt.Errorf("produce %d records: %w", len(records), err)
	}
	return nil
}
