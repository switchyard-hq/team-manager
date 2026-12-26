package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// KafkaTopic is a topic the service publishes to.
type KafkaTopic struct {
	Name       string
	Partitions int32 // how many; more lets more consumers share the load
	Replicas   int16 // copies of each partition; 1 for a single broker
}

// NewKafkaProducer connects a producer to brokers and checks one answers.
// Records wait for every in-sync replica (acks=all) and the producer is
// idempotent, so a retry never writes a record twice. Close it when done.
func NewKafkaProducer(ctx context.Context, brokers []string, clientID string) (*kgo.Client, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(clientID),
		kgo.RequiredAcks(kgo.AllISRAcks()),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}
	if err := client.Ping(ctx); err != nil {
		client.Close()
		return nil, fmt.Errorf("ping kafka: %w", err)
	}
	return client, nil
}

// EnsureKafkaTopic creates topic unless it exists. Topics are created by the
// service, not on first write, so their partitions and replicas are chosen.
func EnsureKafkaTopic(ctx context.Context, client *kgo.Client, topic KafkaTopic) error {
	response, err := kadm.NewClient(client).CreateTopic(ctx, topic.Partitions, topic.Replicas, nil, topic.Name)
	if err == nil {
		err = response.Err
	}
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create kafka topic %s: %w", topic.Name, err)
	}
	return nil
}
