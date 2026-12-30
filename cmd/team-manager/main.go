// Command team-manager runs Switchyard's team manager: operators create
// teams, set their limits and budgets, and issue and revoke their API keys
// through the admin API, signed in with their company account. Every change is written with its domain events to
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
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
	"github.com/switchyard-hq/team-manager/internal/app/peopleadmin"
	"github.com/switchyard-hq/team-manager/internal/app/signin"
	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/infra/metrics"
	"github.com/switchyard-hq/team-manager/internal/infra/outboxrelay"
	"github.com/switchyard-hq/team-manager/internal/infra/postgres"
	"github.com/switchyard-hq/team-manager/internal/infra/rest"
	"github.com/switchyard-hq/team-manager/internal/integrations/companylogin"
	"github.com/switchyard-hq/team-manager/internal/platform"
	"github.com/switchyard-hq/team-manager/resources/database"
)

const (
	// binaryName names the flag set and the error logged when no config
	// (and so no service name) could be loaded.
	binaryName = "team-manager"
	// telemetryFlushTimeout bounds how long shutdown waits for buffered
	// traces and logs to send.
	telemetryFlushTimeout = 5 * time.Second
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

// Run starts team-manager and serves until ctx is done, logging to
// logOutput. args may hold -config <path>; without it the PROFILE env var
// picks the file. getenv supplies secrets. The steps, in order:
//
//  1. Configuration, telemetry (traces and logs over OTLP, a metrics
//     registry) and the logger. A configuration error is returned, not
//     logged, because the logger is built from it.
//  2. Resources: PostgreSQL (migrated when configured) and the Kafka
//     producer, with the tenancy topic made sure of (openResources).
//  3. Services, each given the resources it needs (newServices).
//  4. The HTTP server; pprof on the debug port, when set.
//  5. Background work (the outbox relay) starts beside the server.
//  6. Serve, then shut down gracefully; stop the background work once
//     requests have drained; close the resources.
func Run(ctx context.Context, logOutput io.Writer, args []string, getenv func(string) string) error {
	settings, err := loadConfiguration(args, getenv)
	if err != nil {
		return err
	}
	telemetry, err := platform.SetupTelemetry(ctx, settings.Service.Name, version(), settings.Telemetry.endpoints())
	if err != nil {
		return err
	}
	logger := platform.NewLogger(logOutput, settings.Service.Name, version(), settings.Log.Level,
		telemetryHandlers(telemetry)...)
	defer flushTelemetry(ctx, telemetry, logger)
	registry := platform.NewMetricsRegistry()
	tenancyMetrics := metrics.NewTenancy(registry)
	tracing := rest.Tracing{Tracer: telemetry.Tracer.Tracer(tracerName), Propagator: telemetry.Propagator}

	outside, err := openResources(ctx, settings, logger, getenv)
	if err != nil {
		return err
	}
	defer outside.close()

	teamServices, err := newServices(settings, outside, logger, getenv, tenancyMetrics, tracing)
	if err != nil {
		return err
	}
	health := platform.NewHealth(outside.ready)
	controllers := teamServices.controllers(health)
	controllers.Metrics = rest.NewMetricsController(platform.MetricsHandler(registry))
	controllers.Requests = metrics.NewHTTP(registry)
	server := newServer(settings.Server, rest.NewHandler(logger, controllers))
	debugDone, err := serveDebug(ctx, settings.Server)
	if err != nil {
		return err
	}
	defer func() { <-debugDone }()
	stopBackground := teamServices.startBackground(ctx)

	logger.Info("listening", slog.Int("port", settings.Server.Port), slog.String("config", settings.source))
	err = serve(ctx, server, health, settings.Server)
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
	dsn, err := platform.LoadSecret(getenv, settings.Database.DSNEnv)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if r.databasePool, err = platform.OpenPostgres(ctx, dsn, platform.PostgresPool{
		MaxConns: settings.Database.MaxConns, MinConns: settings.Database.MinConns,
	}); err != nil {
		return err
	}
	if settings.Database.Migrate {
		applied, err := platform.MigratePostgres(ctx, r.databasePool, database.Migrations())
		if err != nil {
			return err
		}
		logger.Info("database migrated", slog.Int("applied", applied))
	}
	if r.eventProducer, err = platform.NewKafkaProducer(ctx, settings.Kafka.Brokers, settings.Service.Name); err != nil {
		return err
	}
	return platform.EnsureKafkaTopic(ctx, r.eventProducer, platform.KafkaTopic{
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
	// signIn signs them in with their company account.
	signIn        *signin.Service
	signInOptions rest.SignInOptions
	adminAuth     *rest.AdminAuth
	serviceAuth   *rest.ServiceAuth
	tracing       rest.Tracing
	logger        *slog.Logger
}

// newServices builds the services, injecting the resources each one needs.
func newServices(
	settings configuration, outside *resources, logger *slog.Logger, getenv func(string) string,
	tenancyMetrics *metrics.Tenancy, tracing rest.Tracing,
) (services, error) {
	repository := postgres.NewRepository(outside.databasePool)
	adminToken, err := platform.LoadSecret(getenv, settings.AdminAPI.AdminTokenEnv)
	if err != nil {
		return services{}, fmt.Errorf("admin_api: %w", err)
	}
	login, companyLoginOn, err := settings.CompanyLogin.settings(getenv)
	if err != nil {
		return services{}, fmt.Errorf("company_login: %w", err)
	}
	signIn := signin.NewService(companylogin.New(login), repository, settings.CompanyLogin.SessionLifetime, time.Now)
	adminAuth, err := rest.NewAdminAuth(adminToken, signIn, settings.AdminAPI.MaxFailures,
		tenancyMetrics.Auditor(repository), time.Now, logger)
	if err != nil {
		return services{}, fmt.Errorf("admin_api: %w", err)
	}
	serviceToken, err := platform.LoadSecret(getenv, settings.InternalAPI.ServiceTokenEnv)
	if err != nil {
		return services{}, fmt.Errorf("internal_api: %w", err)
	}
	serviceAuth, err := rest.NewServiceAuth(serviceToken)
	if err != nil {
		return services{}, fmt.Errorf("internal_api: %w", err)
	}
	return services{
		teamAdmin:    teamadmin.NewService(repository, repository, time.Now, newID, rand.Reader),
		keySnapshots: keysnapshot.NewReader(repository, time.Now),
		outboxRelay: outboxrelay.New(postgres.NewOutbox(outside.databasePool, time.Now),
			tenancyMetrics.Producer(outside.eventProducer),
			outboxrelay.Options{Interval: settings.Outbox.Interval, BatchSize: settings.Outbox.BatchSize}, logger),
		peopleAdmin: peopleadmin.NewService(repository, time.Now, newID),
		signIn:      signIn,
		signInOptions: rest.SignInOptions{
			CompanyLogin: companyLoginOn, SecureCookies: strings.HasPrefix(login.RedirectURL, "https://"),
		},
		adminAuth:   adminAuth,
		serviceAuth: serviceAuth,
		tracing:     tracing,
		logger:      logger,
	}, nil
}

// controllers builds the HTTP controllers over the services.
func (s services) controllers(health *platform.Health) rest.Controllers {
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

// startBackground starts the outbox relay beside the server and returns a
// function that stops it and waits. It gets a context of its own, so the
// events of changes made while requests drain after ctx ends are still
// published.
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

// telemetryHandlers is the extra log handler that exports logs, when on.
func telemetryHandlers(telemetry *platform.Telemetry) []slog.Handler {
	if telemetry.LogHandler == nil {
		return nil
	}
	return []slog.Handler{telemetry.LogHandler}
}

// flushTelemetry sends the traces and logs still buffered, within
// telemetryFlushTimeout, even after ctx has ended.
func flushTelemetry(ctx context.Context, telemetry *platform.Telemetry, logger *slog.Logger) {
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), telemetryFlushTimeout)
	defer cancel()
	if err := telemetry.Shutdown(flushCtx); err != nil {
		logger.Warn("telemetry not all sent before shutdown", slog.Any("error", err))
	}
}

// serveDebug serves pprof on the debug port until ctx ends; the returned
// channel closes when it has stopped. With no debug port it is closed at
// once. Listening happens before it returns, so a port in use fails
// startup.
func serveDebug(ctx context.Context, settings serverConfiguration) (<-chan struct{}, error) {
	done := make(chan struct{})
	if settings.DebugPort == 0 {
		close(done)
		return done, nil
	}
	debugServer := &http.Server{
		Addr: ":" + strconv.Itoa(settings.DebugPort), Handler: platform.DebugHandler(),
		ReadHeaderTimeout: settings.ReadHeaderTimeout,
	}
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", debugServer.Addr)
	if err != nil {
		return nil, fmt.Errorf("debug port: %w", err)
	}
	go func() {
		defer close(done)
		_ = platform.Serve(ctx, debugServer, listener, settings.DrainTimeout)
	}()
	return done, nil
}

// newServer builds the HTTP server from the server block.
func newServer(settings serverConfiguration, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              ":" + strconv.Itoa(settings.Port),
		Handler:           platform.RealIP(settings.trustedProxies(), handler),
		ReadHeaderTimeout: settings.ReadHeaderTimeout,
		IdleTimeout:       settings.IdleTimeout,
	}
}

// serve runs server until ctx is done, then shuts down gracefully: /ready
// turns 503 and the server keeps serving for the shutdown delay, so load
// balancers stop sending traffic first; then in-flight requests get the
// drain timeout to finish.
func serve(ctx context.Context, server *http.Server, health *platform.Health, settings serverConfiguration) error {
	serving, stopServing := context.WithCancel(context.WithoutCancel(ctx))
	defer stopServing()
	go func() {
		select {
		case <-ctx.Done():
		case <-serving.Done():
			return // the server stopped by itself
		}
		health.SetNotReady()
		delay := time.NewTimer(settings.ShutdownDelay)
		defer delay.Stop()
		<-delay.C
		stopServing()
	}()
	if err := platform.ListenAndServe(serving, server, settings.DrainTimeout); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// version is the VCS revision the binary was built from, or "dev".
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return "dev"
}
