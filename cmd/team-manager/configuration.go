package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/switchyard-hq/team-manager/internal/infra/rest"
	"github.com/switchyard-hq/team-manager/internal/integrations/companylogin"
	"github.com/switchyard-hq/team-manager/internal/platform"
)

const (
	// envProfile picks the config file (configuration-<profile>.yaml).
	envProfile = "PROFILE"
	// defaultProfile is used when PROFILE is unset.
	defaultProfile = "local"
	// configPathFormat locates a profile's config file from the working directory.
	configPathFormat = "resources/config/configuration-%s.yaml"
	// defaultDrainTimeout is how long in-flight requests get on shutdown.
	defaultDrainTimeout = 10 * time.Second
	// maxPort is the highest TCP port.
	maxPort = 65535
	// defaultIdleTimeout closes keep-alive connections left idle this long.
	defaultIdleTimeout = 120 * time.Second
	// defaultReadHeaderTimeout bounds slow clients when the config sets none.
	defaultReadHeaderTimeout = 5 * time.Second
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
	errInvalidCIDR      = errors.New("is not a CIDR, like 10.0.0.0/8")
	errInvalidPort      = errors.New("server.port must be between 1 and 65535")
	errInvalidDebugPort = errors.New("server.debug_port must be 0 (off) or a port other than server.port")
	errInvalidURL       = errors.New("must be an absolute http or https URL")
	errMissingName      = errors.New("service.name is required")
	errInvalidLevel     = errors.New("log.level must be debug, info, warn or error")
	errUnexpectedArgs   = errors.New("unexpected arguments")
	errNegativeSetting  = errors.New("must not be negative")
	errRequired         = errors.New("is required")
	errPoolSize         = errors.New("database.min_conns must not exceed database.max_conns")
)

// configuration is configuration-<profile>.yaml: every setting of
// team-manager, one block per concern. Field names mirror the YAML keys.
type configuration struct {
	source       string                    // the file loaded, logged at startup; not read from YAML
	Service      serviceConfiguration      `yaml:"service"`
	Log          logConfiguration          `yaml:"log"`
	Telemetry    telemetryConfiguration    `yaml:"telemetry"`
	Server       serverConfiguration       `yaml:"server"`
	AdminAPI     adminAPIConfiguration     `yaml:"admin_api"`
	CompanyLogin companyLoginConfiguration `yaml:"company_login"`
	InternalAPI  internalAPIConfiguration  `yaml:"internal_api"`
	Database     databaseConfiguration     `yaml:"database"`
	Kafka        kafkaConfiguration        `yaml:"kafka"`
	Outbox       outboxConfiguration       `yaml:"outbox"`
}

// serviceConfiguration names the service in logs, metrics and traces.
type serviceConfiguration struct {
	Name string `yaml:"name"`
}

// logConfiguration is the logging block.
type logConfiguration struct {
	Level string `yaml:"level"` // debug, info, warn or error; empty means info
}

// telemetryConfiguration is where traces and logs are sent, over OTLP/HTTP.
// An empty URL turns that signal off; metrics are scraped from /metrics.
type telemetryConfiguration struct {
	TracesURL string `yaml:"traces_url"` // e.g. http://tempo:4318/v1/traces
	LogsURL   string `yaml:"logs_url"`   // e.g. http://loki:3100/otlp/v1/logs
}

// serverConfiguration is the HTTP server block.
type serverConfiguration struct {
	Port int `yaml:"port"` // TCP port, on every interface
	// DebugPort serves pprof, reachable only inside the network (never
	// published); zero turns it off.
	DebugPort         int           `yaml:"debug_port"`
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"` // zero uses defaultReadHeaderTimeout
	IdleTimeout       time.Duration `yaml:"idle_timeout"`        // zero uses defaultIdleTimeout
	ShutdownDelay     time.Duration `yaml:"shutdown_delay"`      // not ready, still serving, before the drain
	DrainTimeout      time.Duration `yaml:"drain_timeout"`       // zero uses defaultDrainTimeout
	// TrustedProxies are the CIDRs of proxies in front of the service (the
	// nginx edge); from them, X-Real-IP names the client. Empty: none.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// adminAPIConfiguration guards the admin API.
type adminAPIConfiguration struct {
	// AdminTokenEnv names the env var holding the admin token (32+ characters).
	AdminTokenEnv string `yaml:"admin_token_env"`
	// MaxFailures is the bad admin tokens a client IP may send per minute
	// before it is locked out; zero uses 5.
	MaxFailures int `yaml:"max_failures"`
}

// companyLoginConfiguration is the company's OpenID Connect provider, where
// people sign in to the console. Which provider that is belongs to a
// deployment, not to a profile, so env vars say it; with no issuer URL,
// company sign-in is off and only the admin token works.
type companyLoginConfiguration struct {
	// IssuerURLEnv names the env var holding the provider's issuer URL, e.g.
	// https://accounts.google.com.
	IssuerURLEnv string `yaml:"issuer_url_env"`
	// ClientIDEnv and ClientSecretEnv name the env vars holding this
	// service's registration at the provider.
	ClientIDEnv     string `yaml:"client_id_env"`
	ClientSecretEnv string `yaml:"client_secret_env"`
	// PublicURLEnv names the env var holding the URL browsers reach the
	// edge at, e.g. https://switchyard.example.com.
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
	profile := getenv(envProfile)
	if profile == "" {
		profile = defaultProfile
	}
	flags := flag.NewFlagSet(binaryName, flag.ContinueOnError)
	path := flags.String("config", fmt.Sprintf(configPathFormat, profile), "path to the YAML config")
	if err := flags.Parse(args); err != nil {
		return configuration{}, fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return configuration{}, fmt.Errorf("%w: %v", errUnexpectedArgs, flags.Args())
	}
	loaded := configuration{source: *path}
	if err := platform.LoadYAML(*path, &loaded); err != nil {
		return configuration{}, err
	}
	loaded = loaded.withDefaults()
	if err := loaded.validate(); err != nil {
		return configuration{}, fmt.Errorf("invalid config %s: %w", *path, err)
	}
	return loaded, nil
}

// withDefaults returns c with the settings the file left at zero filled in.
func (c configuration) withDefaults() configuration {
	if c.Server.DrainTimeout == 0 {
		c.Server.DrainTimeout = defaultDrainTimeout
	}
	if c.Server.IdleTimeout == 0 {
		c.Server.IdleTimeout = defaultIdleTimeout
	}
	if c.Server.ReadHeaderTimeout == 0 {
		c.Server.ReadHeaderTimeout = defaultReadHeaderTimeout
	}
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
	if c.CompanyLogin.SessionLifetime == 0 {
		c.CompanyLogin.SessionLifetime = defaultSessionLifetime
	}
	return c
}

// validate reports every invalid setting.
func (c configuration) validate() error {
	var errs []error
	if c.Service.Name == "" {
		errs = append(errs, errMissingName)
	}
	if !validLevel(c.Log.Level) {
		errs = append(errs, errInvalidLevel)
	}
	errs = append(errs, c.Server.validate()...)
	errs = append(errs, c.Telemetry.validate()...)
	errs = append(errs, c.Outbox.validate()...)
	errs = append(errs, c.Kafka.validate()...)
	if c.CompanyLogin.SessionLifetime < 0 {
		errs = append(errs, fmt.Errorf("company_login.session_lifetime %w", errNegativeSetting))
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

// endpoints is the telemetry block as the platform takes it.
func (t telemetryConfiguration) endpoints() platform.TelemetryEndpoints {
	return platform.TelemetryEndpoints{Traces: t.TracesURL, Logs: t.LogsURL}
}

// validate checks each URL set is absolute http(s).
func (t telemetryConfiguration) validate() []error {
	var errs []error
	for _, setting := range []struct{ key, value string }{
		{"telemetry.traces_url", t.TracesURL}, {"telemetry.logs_url", t.LogsURL},
	} {
		if setting.value == "" {
			continue
		}
		if err := checkURL(setting.key, setting.value); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// checkURL reports a value that is not an absolute http(s) URL.
func checkURL(key, value string) error {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s %q: %w", key, value, errInvalidURL)
	}
	return nil
}

// settings reads this service's registration at the company login from the
// env vars c names. on is false when no issuer URL is set.
func (c companyLoginConfiguration) settings(getenv func(string) string) (
	settings companylogin.Settings, on bool, err error,
) {
	issuerURL := getenv(c.IssuerURLEnv)
	if issuerURL == "" {
		return companylogin.Settings{}, false, nil
	}
	clientID, publicURL := getenv(c.ClientIDEnv), getenv(c.PublicURLEnv)
	clientSecret, secretErr := platform.LoadSecret(getenv, c.ClientSecretEnv)
	errs := []error{checkURL(c.IssuerURLEnv, issuerURL), checkURL(c.PublicURLEnv, publicURL), secretErr}
	if clientID == "" {
		errs = append(errs, fmt.Errorf("%s %w", c.ClientIDEnv, errRequired))
	}
	if err := errors.Join(errs...); err != nil {
		return companylogin.Settings{}, false, err
	}
	return companylogin.Settings{
		IssuerURL: issuerURL, ClientID: clientID, ClientSecret: clientSecret,
		RedirectURL: strings.TrimSuffix(publicURL, "/") + rest.SignInCallbackPath,
	}, true, nil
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

// trustedProxies parses TrustedProxies; validate has checked them.
func (s serverConfiguration) trustedProxies() []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(s.TrustedProxies))
	for _, cidr := range s.TrustedProxies {
		if prefix, err := netip.ParsePrefix(cidr); err == nil {
			prefixes = append(prefixes, prefix.Masked())
		}
	}
	return prefixes
}

// validate reports every invalid setting in the server block.
func (s serverConfiguration) validate() []error {
	var errs []error
	if s.Port < 1 || s.Port > maxPort {
		errs = append(errs, errInvalidPort)
	}
	if s.DebugPort < 0 || s.DebugPort > maxPort || s.DebugPort == s.Port {
		errs = append(errs, errInvalidDebugPort)
	}
	for key, value := range map[string]time.Duration{
		"drain_timeout": s.DrainTimeout, "idle_timeout": s.IdleTimeout,
		"shutdown_delay": s.ShutdownDelay, "read_header_timeout": s.ReadHeaderTimeout,
	} {
		if value < 0 {
			errs = append(errs, fmt.Errorf("server.%s %w", key, errNegativeSetting))
		}
	}
	for _, cidr := range s.TrustedProxies {
		if _, err := netip.ParsePrefix(cidr); err != nil {
			errs = append(errs, fmt.Errorf("server.trusted_proxies %q: %w", cidr, errInvalidCIDR))
		}
	}
	return errs
}

// validLevel reports whether level is a log level slog knows, or empty.
func validLevel(level string) bool {
	if level == "" {
		return true
	}
	var parsed slog.Level
	return parsed.UnmarshalText([]byte(level)) == nil
}
