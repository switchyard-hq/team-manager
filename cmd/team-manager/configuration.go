package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/switchyard-hq/go-service-kit/config"
)

const (
	// defaultMaxConns sizes the database pool when the config does not.
	defaultMaxConns = 10
	// defaultOutboxInterval is the relay's pause while the outbox is empty.
	defaultOutboxInterval = time.Second
	// defaultOutboxBatchSize is how many events the relay publishes per transaction.
	defaultOutboxBatchSize = 100
	// defaultTopicPartitions lets three consumers share the tenancy topic.
	defaultTopicPartitions = 3
	// defaultTopicReplicas suits one broker.
	defaultTopicReplicas = 1
	// defaultSessionLifetime is how long a person stays signed in: a workday.
	defaultSessionLifetime = 12 * time.Hour
)

var (
	errNegativeSetting = errors.New("must not be negative")
	errRequired        = errors.New("is required")
	errPoolSize        = errors.New("database.min_conns must not exceed database.max_conns")
)

// configuration is configuration-<profile>.yaml: every setting of
// team-manager, one block per concern. Field names mirror the YAML keys.
type configuration struct {
	config.CommonSettings `yaml:",inline"`

	source string // the file loaded, logged at startup; not read from YAML

	AdminAPI    adminAPIConfiguration    `yaml:"admin_api"`
	SignIn      signInConfiguration      `yaml:"sign_in"`
	InternalAPI internalAPIConfiguration `yaml:"internal_api"`
	Database    databaseConfiguration    `yaml:"database"`
	Kafka       kafkaConfiguration       `yaml:"kafka"`
	Outbox      outboxConfiguration      `yaml:"outbox"`
}

// adminAPIConfiguration guards the admin API.
type adminAPIConfiguration struct {
	// AdminTokenEnv names the env var holding the admin token (32+ characters).
	AdminTokenEnv string `yaml:"admin_token_env"`
	// MaxFailures is the bad admin tokens a client IP may send per minute
	// before it is locked out; zero uses 5.
	MaxFailures int `yaml:"max_failures"`
}

// signInConfiguration is how people sign in to the console.
type signInConfiguration struct {
	// PublicURLEnv names the env var holding the URL browsers reach the
	// edge at, e.g. https://switchyard.example.com. Only with a plain http
	// one does the session cookie travel over plain http.
	PublicURLEnv string `yaml:"public_url_env"`
	// SessionLifetime is how long a person stays signed in; zero uses 12h.
	SessionLifetime time.Duration `yaml:"session_lifetime"`
}

// internalAPIConfiguration guards the API other Switchyard services call.
type internalAPIConfiguration struct {
	// ServiceTokenEnv names the env var holding the service token the
	// services share (32+ characters).
	ServiceTokenEnv string `yaml:"service_token_env"`
}

// databaseConfiguration is the PostgreSQL pool. The DSN, which holds the
// password, comes from the env var dsn_env names.
type databaseConfiguration struct {
	DSNEnv   string `yaml:"dsn_env"`
	MaxConns int32  `yaml:"max_conns"` // zero uses defaultMaxConns
	MinConns int32  `yaml:"min_conns"` // connections kept open when idle
	Migrate  bool   `yaml:"migrate"`   // apply new migrations at startup
}

// kafkaConfiguration is where tenancy events are published. The topic is
// created at startup with these partitions and replicas.
type kafkaConfiguration struct {
	Brokers         []string `yaml:"brokers"`
	TopicPartitions int32    `yaml:"topic_partitions"` // zero uses defaultTopicPartitions
	TopicReplicas   int16    `yaml:"topic_replicas"`   // zero uses defaultTopicReplicas
}

// outboxConfiguration paces the relay that publishes the outbox to Kafka.
type outboxConfiguration struct {
	Interval  time.Duration `yaml:"interval"`   // pause while the outbox is empty; zero uses 1s
	BatchSize int           `yaml:"batch_size"` // events per transaction; zero uses 100
}

// loadConfiguration reads the file named by -config, or the PROFILE's file.
func loadConfiguration(args []string, getenv func(string) string) (configuration, error) {
	var loaded configuration
	path, err := config.Load(binaryName, args, getenv, &loaded)
	if err != nil {
		return configuration{}, err
	}
	loaded.source = path
	loaded = loaded.withDefaults()
	if err := loaded.validate(); err != nil {
		return configuration{}, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return loaded, nil
}

// withDefaults returns c with the settings the file left at zero filled in.
func (c configuration) withDefaults() configuration {
	c.CommonSettings = c.WithDefaults()
	if c.Database.MaxConns == 0 {
		c.Database.MaxConns = defaultMaxConns
	}
	if c.Outbox.Interval == 0 {
		c.Outbox.Interval = defaultOutboxInterval
	}
	if c.Outbox.BatchSize == 0 {
		c.Outbox.BatchSize = defaultOutboxBatchSize
	}
	if c.Kafka.TopicPartitions == 0 {
		c.Kafka.TopicPartitions = defaultTopicPartitions
	}
	if c.Kafka.TopicReplicas == 0 {
		c.Kafka.TopicReplicas = defaultTopicReplicas
	}
	if c.SignIn.SessionLifetime == 0 {
		c.SignIn.SessionLifetime = defaultSessionLifetime
	}
	return c
}

// validate reports every invalid setting.
func (c configuration) validate() error {
	errs := []error{c.Validate()}
	errs = append(errs, c.Outbox.validate()...)
	errs = append(errs, c.Kafka.validate()...)
	if c.SignIn.SessionLifetime < 0 {
		errs = append(errs, fmt.Errorf("sign_in.session_lifetime %w", errNegativeSetting))
	}
	if c.Database.MinConns > c.Database.MaxConns {
		errs = append(errs, errPoolSize)
	}
	required := []struct {
		key string
		set bool
	}{
		{"admin_api.admin_token_env", c.AdminAPI.AdminTokenEnv != ""},
		{"internal_api.service_token_env", c.InternalAPI.ServiceTokenEnv != ""},
		{"database.dsn_env", c.Database.DSNEnv != ""},
		{"kafka.brokers", len(c.Kafka.Brokers) > 0},
	}
	for _, setting := range required {
		if !setting.set {
			errs = append(errs, fmt.Errorf("%s %w", setting.key, errRequired))
		}
	}
	return errors.Join(errs...)
}

// secureCookies reports whether browsers reach the edge over https only.
func (c signInConfiguration) secureCookies(getenv func(string) string) (bool, error) {
	publicURL := getenv(c.PublicURLEnv)
	if publicURL == "" {
		return true, nil
	}
	return strings.HasPrefix(publicURL, "https://"), config.CheckURL(c.PublicURLEnv, publicURL)
}

// validate reports every negative setting in the outbox block.
func (o outboxConfiguration) validate() []error {
	var errs []error
	for name, negative := range map[string]bool{"interval": o.Interval < 0, "batch_size": o.BatchSize < 0} {
		if negative {
			errs = append(errs, fmt.Errorf("outbox.%s %w", name, errNegativeSetting))
		}
	}
	return errs
}

// validate reports every negative setting in the kafka block.
func (k kafkaConfiguration) validate() []error {
	var errs []error
	for name, negative := range map[string]bool{
		"topic_partitions": k.TopicPartitions < 0, "topic_replicas": k.TopicReplicas < 0,
	} {
		if negative {
			errs = append(errs, fmt.Errorf("kafka.%s %w", name, errNegativeSetting))
		}
	}
	return errs
}
