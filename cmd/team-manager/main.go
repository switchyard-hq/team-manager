// Command team-manager runs Switchyard's team manager: operators create
// teams, set their limits and budgets, and issue and revoke their API keys
// through the admin API, signed in with an email and password. Every change is written with its domain events to
// an outbox in PostgreSQL and relayed to Kafka; the gateways load the
// active keys from the internal key-snapshot API.
//
// This file is the composition root: it opens every resource the service
// uses, injects them into the services, builds the HTTP server, and owns
// startup and graceful shutdown. Business logic never goes here.
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/switchyard-hq/go-service-kit/buildinfo"
	"github.com/switchyard-hq/go-service-kit/httpapi"
	"github.com/switchyard-hq/go-service-kit/httpserver"
	"github.com/switchyard-hq/go-service-kit/kafka"
	"github.com/switchyard-hq/go-service-kit/logging"
	"github.com/switchyard-hq/go-service-kit/postgrespool"
	"github.com/switchyard-hq/go-service-kit/prometheusmetrics"
	"github.com/switchyard-hq/go-service-kit/secret"
	"github.com/switchyard-hq/go-service-kit/telemetry"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
	"github.com/switchyard-hq/team-manager/internal/app/peopleadmin"
	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/infra/metrics"
	"github.com/switchyard-hq/team-manager/internal/infra/outboxrelay"
	"github.com/switchyard-hq/team-manager/internal/infra/passwords"
	"github.com/switchyard-hq/team-manager/internal/infra/postgres"
	"github.com/switchyard-hq/team-manager/internal/infra/rest"
	"github.com/switchyard-hq/team-manager/resources/database"
)

const (
	// binaryName names the flag set and the error logged when no config
	// (and so no service name) could be loaded.
	binaryName = "team-manager"
	// tracerName is the instrumentation scope of the service's spans.
	tracerName = "github.com/switchyard-hq/team-manager"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	if err := Run(ctx, os.Stdout, os.Args[1:], os.Getenv); err != nil {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).Error(binaryName+" stopped", slog.Any("error", err))
		stop() // os.Exit skips deferred calls
		os.Exit(1)
	}
	stop()
}

// Run starts team-manager and serves until ctx is done, then drains: requests
// finish first, background work stops next, resources close last. args may
// hold -config <path>, else PROFILE picks the file; getenv supplies secrets.
// A configuration error is returned, not logged: the logger is built from it.
func Run(ctx context.Context, logOutput io.Writer, args []string, getenv func(string) string) error {
	settings, err := loadConfiguration(args, getenv)
	if err != nil {
		return err
	}
	serviceTelemetry, err := telemetry.Setup(ctx, settings.Service.Name, buildinfo.Version(), settings.Telemetry)
	if err != nil {
		return err
	}
	logger := logging.New(logOutput, settings.Service.Name, buildinfo.Version(), settings.Log.Level,
		serviceTelemetry.LogHandlers...)
	defer serviceTelemetry.Flush(ctx, logger)
	registry := prometheusmetrics.NewRegistry()
	tenancyMetrics := metrics.NewTenancy(registry)
	tracing := httpapi.Tracing{Tracer: serviceTelemetry.Tracer.Tracer(tracerName), Propagator: serviceTelemetry.Propagator}

	outside, err := openResources(ctx, settings, logger, getenv)
	if err != nil {
		return err
	}
	defer outside.close()

	teamServices, err := newServices(settings, outside, logger, getenv, tenancyMetrics, tracing)
	if err != nil {
		return err
	}
	health := httpserver.NewHealth(outside.ready)
	controllers := teamServices.controllers(health)
	controllers.Metrics = rest.NewMetricsController(prometheusmetrics.Handler(registry))
	controllers.Requests = prometheusmetrics.NewHTTP(registry, prometheusmetrics.AdminRequestBuckets())
	debugDone, err := httpserver.ServeDebug(ctx, settings.Server)
	if err != nil {
		return err
	}
	defer func() { <-debugDone }()
	stopBackground := teamServices.startBackground(ctx)

	logger.Info("listening", slog.Int("port", settings.Server.Port), slog.String("config", settings.source))
	err = httpserver.Serve(ctx, settings.Server, rest.NewHandler(logger, controllers), health)
	stopBackground()
	if err != nil {
		return err
	}
	logger.Info("stopped cleanly")
	return nil
}

// resources are the outside systems team-manager talks to, opened once in
// openResources and closed in close, in reverse order.
type resources struct {
	// databasePool is team-manager's own PostgreSQL database.
	databasePool *pgxpool.Pool
	// eventProducer publishes the outbox's tenancy events.
	eventProducer *kgo.Client
}

// openResources opens the database (migrating it when configured) and the
// Kafka producer; if one fails, the ones already open are closed.
func openResources(
	ctx context.Context, settings configuration, logger *slog.Logger, getenv func(string) string,
) (*resources, error) {
	opened := &resources{}
	if err := opened.open(ctx, settings, logger, getenv); err != nil {
		opened.close()
		return nil, err
	}
	return opened, nil
}

func (r *resources) open(
	ctx context.Context, settings configuration, logger *slog.Logger, getenv func(string) string,
) error {
	dsn, err := secret.Load(getenv, settings.Database.DSNEnv)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if r.databasePool, err = postgrespool.Open(ctx, dsn, postgrespool.Size{
		MaxConns: settings.Database.MaxConns, MinConns: settings.Database.MinConns,
	}); err != nil {
		return err
	}
	if settings.Database.Migrate {
		applied, err := postgrespool.Migrate(ctx, r.databasePool, database.Migrations())
		if err != nil {
			return err
		}
		logger.Info("database migrated", slog.Int("applied", applied))
	}
	if r.eventProducer, err = kafka.NewProducer(ctx, settings.Kafka.Brokers, settings.Service.Name); err != nil {
		return err
	}
	return kafka.EnsureTopic(ctx, r.eventProducer, kafka.Topic{
		Name: postgres.TenancyTopic, Partitions: settings.Kafka.TopicPartitions, Replicas: settings.Kafka.TopicReplicas,
	})
}

// ready is the readiness check: the database answers.
func (r *resources) ready(ctx context.Context) error {
	if err := r.databasePool.Ping(ctx); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	return nil
}

// close releases the resources, in reverse order of opening.
func (r *resources) close() {
	if r.eventProducer != nil {
		r.eventProducer.Close()
	}
	if r.databasePool != nil {
		r.databasePool.Close()
	}
}

// services are team-manager's use cases, each built from the resources it
// needs.
type services struct {
	// teamAdmin runs the admin API's use cases over teams and keys.
	teamAdmin *teamadmin.Service
	// keySnapshots reads the active keys the gateways load.
	keySnapshots *keysnapshot.Reader
	// outboxRelay publishes the outbox's events to Kafka.
	outboxRelay *outboxrelay.Relay
	// peopleAdmin says who may use the console.
	peopleAdmin *peopleadmin.Service
	// signIn signs them up, in and out.
	signIn        *signin.Service
	signInOptions rest.SignInOptions
	adminAuth     *rest.AdminAuth
	serviceAuth   *httpapi.ServiceAuth
	tracing       httpapi.Tracing
	logger        *slog.Logger
}

// newServices builds the services, injecting the resources each one needs.
func newServices(
	settings configuration, outside *resources, logger *slog.Logger, getenv func(string) string,
	tenancyMetrics *metrics.Tenancy, tracing httpapi.Tracing,
) (services, error) {
	repository := postgres.NewRepository(outside.databasePool)
	adminToken, err := secret.Load(getenv, settings.AdminAPI.AdminTokenEnv)
	if err != nil {
		return services{}, fmt.Errorf("admin_api: %w", err)
	}
	secureCookies, err := settings.SignIn.secureCookies(getenv)
	if err != nil {
		return services{}, fmt.Errorf("sign_in: %w", err)
	}
	signIn := signin.NewService(passwords.NewHasher(), repository, settings.SignIn.SessionLifetime, time.Now, newID)
	adminAuth, err := rest.NewAdminAuth(adminToken, signIn, settings.AdminAPI.MaxFailures,
		tenancyMetrics.Auditor(repository), time.Now, logger)
	if err != nil {
		return services{}, fmt.Errorf("admin_api: %w", err)
	}
	serviceToken, err := secret.Load(getenv, settings.InternalAPI.ServiceTokenEnv)
	if err != nil {
		return services{}, fmt.Errorf("internal_api: %w", err)
	}
	serviceAuth, err := httpapi.NewServiceAuth(serviceToken)
	if err != nil {
		return services{}, fmt.Errorf("internal_api: %w", err)
	}
	return services{
		teamAdmin:    teamadmin.NewService(repository, repository, time.Now, newID, rand.Reader),
		keySnapshots: keysnapshot.NewReader(repository, time.Now),
		outboxRelay: outboxrelay.New(postgres.NewOutbox(outside.databasePool, time.Now),
			tenancyMetrics.Producer(outside.eventProducer),
			outboxrelay.Options{Interval: settings.Outbox.Interval, BatchSize: settings.Outbox.BatchSize}, logger),
		peopleAdmin:   peopleadmin.NewService(repository, time.Now, newID),
		signIn:        signIn,
		signInOptions: rest.SignInOptions{SecureCookies: secureCookies},
		adminAuth:     adminAuth,
		serviceAuth:   serviceAuth,
		tracing:       tracing,
		logger:        logger,
	}, nil
}

// controllers builds the HTTP controllers over the services.
func (s services) controllers(health *httpserver.Health) rest.Controllers {
	return rest.Controllers{
		Health:      rest.NewHealthController(health),
		Docs:        rest.NewDocsController(),
		Admin:       rest.NewAdminController(s.teamAdmin, s.adminAuth, time.Now, s.logger),
		People:      rest.NewPeopleController(s.peopleAdmin, s.adminAuth, s.logger),
		SignIn:      rest.NewSignInController(s.signIn, s.signInOptions, s.adminAuth, s.serviceAuth, s.logger),
		KeySnapshot: rest.NewKeySnapshotController(s.keySnapshots, s.serviceAuth, s.logger),
		Tracing:     s.tracing,
	}
}

// startBackground starts the outbox relay and returns a function that stops
// it. It outlives ctx, so changes made while requests drain are published.
func (s services) startBackground(ctx context.Context) (stop func()) {
	backgroundCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var workers sync.WaitGroup
	workers.Go(func() { s.outboxRelay.Run(backgroundCtx) })
	return func() {
		cancel()
		workers.Wait()
	}
}

// newID makes a time-ordered unique ID (UUIDv7) for a new team, key or person.
func newID() string {
	return uuid.Must(uuid.NewV7()).String()
}
