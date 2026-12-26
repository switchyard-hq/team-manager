// Package testutil starts the real dependencies that integration and e2e
// tests share, in containers (Testcontainers), on the images deploy/compose.yaml
// runs.
package testutil

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"time"

	dockercontainer "github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	// KafkaImage is the broker the tests run against; keep it in step with
	// deploy/compose.yaml. The GraalVM native build of Apache Kafka: same
	// broker and settings, ready in about 1s with ~180 MiB (the JVM image
	// takes ~7s and ~300 MiB; Redpanda ~2s and ~470 MiB, measured 2026-12-22).
	KafkaImage = "apache/kafka-native:4.1.1"
	// kafkaStartTimeout bounds how long the broker may take to come up.
	kafkaStartTimeout = 2 * time.Minute
)

var errNotTCP = errors.New("listener address is not TCP")

// Kafka is a running single-node broker.
type Kafka struct {
	// Broker is the address clients dial, such as "localhost:51234".
	Broker    string
	container testcontainers.Container
}

// StartKafka starts a single-node KRaft broker on localhost:port; port 0
// picks a free one. The broker must advertise the address clients reach it
// on before it starts, so the host port maps to the same port inside the
// container.
func StartKafka(ctx context.Context, port int) (*Kafka, error) {
	if port == 0 {
		var err error
		if port, err = freePort(ctx); err != nil {
			return nil, err
		}
	}
	portText := strconv.Itoa(port)
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:              KafkaImage,
		ExposedPorts:       []string{portText + "/tcp"},
		HostConfigModifier: bindSamePort(portText),
		Env: map[string]string{
			"KAFKA_NODE_ID":                          "1",
			"KAFKA_PROCESS_ROLES":                    "broker,controller",
			"KAFKA_LISTENERS":                        "PLAINTEXT://:" + portText + ",CONTROLLER://:9093",
			"KAFKA_ADVERTISED_LISTENERS":             "PLAINTEXT://localhost:" + portText,
			"KAFKA_CONTROLLER_LISTENER_NAMES":        "CONTROLLER",
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":   "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":         "1@localhost:9093",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR": "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":    "1",
			"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS": "0",
			"KAFKA_AUTO_CREATE_TOPICS_ENABLE":        "false",
		},
		WaitingFor: wait.ForLog("Kafka Server started").WithStartupTimeout(kafkaStartTimeout),
		Started:    true,
	})
	if err != nil {
		return nil, fmt.Errorf("start kafka: %w", err)
	}
	return &Kafka{Broker: "localhost:" + portText, container: container}, nil
}

// Stop removes the broker.
func (k *Kafka) Stop(ctx context.Context) error {
	if err := k.container.Terminate(ctx); err != nil {
		return fmt.Errorf("stop kafka: %w", err)
	}
	return nil
}

// bindSamePort publishes the container's port on the same localhost port,
// so the address a service advertises is the one clients dial.
func bindSamePort(port string) func(*dockercontainer.HostConfig) {
	containerPort := network.MustParsePort(port + "/tcp")
	return func(config *dockercontainer.HostConfig) {
		config.PortBindings = network.PortMap{containerPort: {{
			HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: port,
		}}}
	}
}

// freePort asks the OS for a port nobody is using.
func freePort(ctx context.Context) (int, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find a free port: %w", err)
	}
	defer func() { _ = listener.Close() }()
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("find a free port: %w: %v", errNotTCP, listener.Addr())
	}
	return addr.Port, nil
}
