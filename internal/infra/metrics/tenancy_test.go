package metrics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

var errDown = errors.New("down")

// fakePorts answers every audit and produce call the same way.
type fakePorts struct{ err error }

func (f fakePorts) RecordAuthFailure(context.Context, string, time.Time) error { return f.err }

func (f fakePorts) ProduceSync(context.Context, ...*kgo.Record) kgo.ProduceResults {
	return kgo.ProduceResults{{Err: f.err}}
}

func TestTenancyMetrics_AuthFailuresCounted(t *testing.T) {
	t.Parallel()
	metrics := NewTenancy(prometheus.NewRegistry())
	require.NoError(t, metrics.Auditor(fakePorts{}).RecordAuthFailure(t.Context(), "10.0.0.1", time.Now()))
	require.ErrorIs(t, metrics.Auditor(fakePorts{err: errDown}).RecordAuthFailure(t.Context(), "10.0.0.1", time.Now()),
		errDown, "the audit log's error still reaches the caller")
	assert.InDelta(t, 2, testutil.ToFloat64(metrics.authFailures), 0, "counted even when the audit log is down")
}

func TestTenancyMetrics_OutboxPublishes(t *testing.T) {
	t.Parallel()
	metrics := NewTenancy(prometheus.NewRegistry())
	records := []*kgo.Record{{}, {}, {}}
	require.NoError(t, metrics.Producer(fakePorts{}).ProduceSync(t.Context(), records...).FirstErr())
	require.Error(t, metrics.Producer(fakePorts{err: errDown}).ProduceSync(t.Context(), records...).FirstErr())
	assert.InDelta(t, 3, testutil.ToFloat64(metrics.outboxPublished), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.outboxFailures), 0)
}
