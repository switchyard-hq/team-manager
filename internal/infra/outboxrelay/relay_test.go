package outboxrelay

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/switchyard-hq/team-manager/internal/infra/postgres"
)

// fakeOutbox serves queued messages in batches, keeping them when publish
// fails, as postgres.Outbox does.
type fakeOutbox struct {
	mu     sync.Mutex
	queued []postgres.OutboxMessage
	err    error
	calls  int
}

func (f *fakeOutbox) Relay(
	ctx context.Context, limit int, publish func(context.Context, []postgres.OutboxMessage) error,
) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return 0, f.err
	}
	batch := f.queued[:min(limit, len(f.queued))]
	if len(batch) == 0 {
		return 0, nil
	}
	if err := publish(ctx, batch); err != nil {
		return 0, err
	}
	f.queued = f.queued[len(batch):]
	return len(batch), nil
}

func (f *fakeOutbox) remaining() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queued)
}

// fakeProducer keeps the records it is given, or fails.
type fakeProducer struct {
	mu      sync.Mutex
	records []*kgo.Record
	err     error
}

func (f *fakeProducer) ProduceSync(_ context.Context, records ...*kgo.Record) kgo.ProduceResults {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return kgo.ProduceResults{{Err: f.err}}
	}
	f.records = append(f.records, records...)
	results := make(kgo.ProduceResults, 0, len(records))
	for _, record := range records {
		results = append(results, kgo.ProduceResult{Record: record})
	}
	return results
}

func (f *fakeProducer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.records)
}

func messages(n int) []postgres.OutboxMessage {
	batch := make([]postgres.OutboxMessage, n)
	for i := range batch {
		batch[i] = postgres.OutboxMessage{
			ID: int64(i + 1), Topic: postgres.TenancyTopic, Key: "team-1", EventType: "team.created",
			Payload: []byte(`{"type":"team.created"}`), OccurredAt: time.Unix(int64(i), 0).UTC(),
		}
	}
	return batch
}

func TestRelay_PublishesEveryBatchInOrder(t *testing.T) {
	t.Parallel()
	outbox := &fakeOutbox{queued: messages(5)}
	producer := &fakeProducer{}
	relay := New(outbox, producer, Options{BatchSize: 2, Interval: time.Hour}, slog.Default())

	relay.drain(t.Context())
	require.Equal(t, 5, producer.count(), "full batches keep the drain going")
	assert.Equal(t, 0, outbox.remaining())
	first := producer.records[0]
	assert.Equal(t, postgres.TenancyTopic, first.Topic)
	assert.Equal(t, []byte("team-1"), first.Key)
	assert.Equal(t, time.Unix(0, 0).UTC(), first.Timestamp)
	assert.Equal(t, []kgo.RecordHeader{{Key: "event_type", Value: []byte("team.created")}}, first.Headers)
	assert.Equal(t, time.Unix(4, 0).UTC(), producer.records[4].Timestamp)
}

func TestRelay_KeepsMessagesWhenKafkaFails(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	outbox := &fakeOutbox{queued: messages(3)}
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	relay := New(outbox, &fakeProducer{err: errors.New("broker down")}, Options{}, logger)

	relay.drain(t.Context())
	assert.Equal(t, 3, outbox.remaining())
	assert.Contains(t, logs.String(), "broker down")
}

func TestRelay_RunRetriesUntilStopped(t *testing.T) {
	t.Parallel()
	outbox := &fakeOutbox{err: errors.New("database down")}
	relay := New(outbox, &fakeProducer{}, Options{Interval: time.Millisecond}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		relay.Run(ctx)
		close(done)
	}()

	assert.Eventually(t, func() bool {
		outbox.mu.Lock()
		defer outbox.mu.Unlock()
		return outbox.calls >= 3
	}, time.Second, time.Millisecond)
	cancel()
	assert.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, time.Second, time.Millisecond)
}

func TestNew_Defaults(t *testing.T) {
	t.Parallel()
	relay := New(&fakeOutbox{}, &fakeProducer{}, Options{}, slog.Default())
	assert.Equal(t, Options{Interval: defaultInterval, BatchSize: defaultBatch}, relay.options)
}
