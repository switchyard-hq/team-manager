//go:build integration

package platform

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/switchyard-hq/team-manager/internal/testutil"
)

// broker is the one Kafka broker the package's tests share, each on its
// own topics and groups: brokers booting side by side on a small CI runner
// have crashed on start.
var broker string //nolint:gochecknoglobals // set once by TestMain

func TestMain(m *testing.M) {
	os.Exit(runIntegration(m))
}

func runIntegration(m *testing.M) int {
	ctx := context.Background()
	kafka, err := testutil.StartKafka(ctx, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = kafka.Stop(ctx) }()
	broker = kafka.Broker
	return m.Run()
}

func TestKafka_ProduceToAnEnsuredTopic(t *testing.T) {
	t.Parallel()

	producer, err := NewKafkaProducer(t.Context(), []string{broker}, "switchyard-test")
	require.NoError(t, err)
	t.Cleanup(producer.Close)

	topic := KafkaTopic{Name: "switchyard.test.v1", Partitions: 3, Replicas: 1}
	require.NoError(t, EnsureKafkaTopic(t.Context(), producer, topic))
	require.NoError(t, EnsureKafkaTopic(t.Context(), producer, topic), "an existing topic is fine")

	record := &kgo.Record{Topic: topic.Name, Key: []byte("team-1"), Value: []byte(`{"n":1}`)}
	require.NoError(t, producer.ProduceSync(t.Context(), record).FirstErr())

	consumer, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.ConsumeTopics(topic.Name),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	t.Cleanup(consumer.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	fetches := consumer.PollFetches(ctx)
	require.NoError(t, fetches.Err())
	records := fetches.Records()
	require.Len(t, records, 1)
	assert.Equal(t, []byte(`{"n":1}`), records[0].Value)
}

func TestNewKafkaProducer_UnreachableBroker(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := NewKafkaProducer(ctx, []string{"127.0.0.1:1"}, "switchyard-test")
	require.Error(t, err)
}
