//go:build e2e

// Package main_test is team-manager's end-to-end spec. It runs the real
// Run, wired the way production wires it, against a real PostgreSQL and
// Kafka (in containers). The operator and the gateway are played by the
// tests: they call the admin API as the console does, read the tenancy
// topic as a gateway does, and call the key-snapshot API as its key loader
// does.
//
// TestMain mirrors main.go step by step: it starts the resources the
// service needs, points the shipped test profile at them, starts the
// service and waits until it is healthy, runs the scenarios, then shuts the
// service down gracefully and closes the resources.
//
// main_test.go holds the harness and the startup scenarios (config, logs,
// a clean stop). Every other file covers one use case end to end:
// teams_test.go (teams, keys, their audit trail and events),
// people_test.go (who may sign in, and what each role may do),
// sign_in_test.go (signing in with a company account, sessions) and
// key_snapshot_test.go (the internal API the gateways load keys from).
package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	main "github.com/switchyard-hq/team-manager/cmd/team-manager"
	"github.com/switchyard-hq/team-manager/internal/mock/companylogin"
	"github.com/switchyard-hq/team-manager/internal/testutil"
)

const (
	// waitFor bounds each eventual check and shutdown.
	waitFor = 5 * time.Second
	// startupWait bounds a service's startup.
	startupWait = 15 * time.Second
	// eventWait bounds how long an event takes to reach the tenancy topic.
	eventWait = 30 * time.Second
	// requestTimeout bounds one HTTP call from a test.
	requestTimeout = 10 * time.Second
	// tick is how often an eventual check polls.
	tick = 20 * time.Millisecond
	// publicURL is where browsers reach the service under test.
	publicURL = "http://127.0.0.1:" + testProfilePort
	// testProfilePort must match server.port in configuration-test.yaml.
	testProfilePort = "18081"
	// testProfileKafkaPort must match kafka.brokers in configuration-test.yaml.
	testProfileKafkaPort = 19092
	// tenancyTopic is the topic team-manager publishes tenancy events to.
	tenancyTopic = "switchyard.tenancy.v1"
	// postgresImage must match the umbrella repo's deploy/compose.yaml.
	postgresImage = "postgres:19-alpine"
	// testAdminToken and testServiceToken are the tokens the service under
	// test gets.
	testAdminToken   = "e2e-admin-token-0123456789abcdefghij"  //nolint:gosec // a made-up token for the test service
	testServiceToken = "e2e-service-token-0123456789abcdefghi" //nolint:gosec // a made-up token for the test service
	// containerTimeout bounds starting and stopping the containers.
	containerTimeout = 3 * time.Minute
)

var errRunStopped = errors.New("the service stopped before it was healthy")

// Set once by TestMain, then only read.
var (
	// serviceURL is the base URL of the service TestMain starts.
	serviceURL string //nolint:gochecknoglobals // see above
	// databaseURL and kafkaBroker reach the containers, so scenarios can
	// check what the service wrote and published.
	databaseURL string //nolint:gochecknoglobals // see above
	kafkaBroker string //nolint:gochecknoglobals // see above
	// companyLoginURL is the mock company login people sign in at.
	companyLoginURL string //nolint:gochecknoglobals // see above
)

func TestMain(m *testing.M) {
	os.Exit(runE2E(m))
}

// runE2E does what main.Run does in production, for the e2e tests, and
// returns the exit code.
func runE2E(m *testing.M) int {
	// 1. Resources: PostgreSQL and Kafka; the service creates its topic.
	stopContainers, err := startContainers()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	defer stopContainers()
	stopCompanyLogin, err := startCompanyLogin()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	defer stopCompanyLogin()

	// 2. Config: the shipped test profile, which points at those resources;
	// secrets come from testEnv.
	args := []string{"-config", shipped("test")}

	// 3. Start the service and wait until it is healthy.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, io.Discard, args, testEnv) }()
	serviceURL = "http://127.0.0.1:" + testProfilePort
	if err := waitHealthy(serviceURL, done); err != nil {
		fmt.Fprintln(os.Stderr, "e2e: start the service:", err)
		return 1
	}

	// 4. Run the scenarios.
	code := m.Run()

	// 5. Graceful shutdown: Run must return nil soon after its context ends.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			fmt.Fprintln(os.Stderr, "e2e: the service did not stop cleanly:", err)
			code = 1
		}
	case <-time.After(waitFor):
		fmt.Fprintln(os.Stderr, "e2e: the service did not stop within", waitFor)
		code = 1
	}
	return code
}

// startContainers starts PostgreSQL and Kafka and returns a function that
// removes them.
func startContainers() (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), containerTimeout)
	defer cancel()
	database, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase("team_manager"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		return nil, fmt.Errorf("start postgres: %w", err)
	}
	stopDatabase := func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), containerTimeout)
		defer stopCancel()
		_ = database.Terminate(stopCtx)
	}
	if databaseURL, err = database.ConnectionString(ctx, "sslmode=disable"); err != nil {
		stopDatabase()
		return nil, fmt.Errorf("postgres dsn: %w", err)
	}
	kafka, err := testutil.StartKafka(ctx, testProfileKafkaPort)
	if err != nil {
		stopDatabase()
		return nil, err
	}
	kafkaBroker = kafka.Broker
	stop := func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), containerTimeout)
		defer stopCancel()
		_ = kafka.Stop(stopCtx)
		stopDatabase()
	}
	return stop, nil
}

// startCompanyLogin serves the mock company login and returns a function
// that stops it.
func startCompanyLogin() (func(), error) {
	server := httptest.NewUnstartedServer(nil)
	companyLoginURL = "http://" + server.Listener.Addr().String()
	provider, err := companylogin.NewProvider(companyLoginURL, companyLoginURL, publicURL+"/admin/v1/sign-in/callback")
	if err != nil {
		return nil, fmt.Errorf("start the company login: %w", err)
	}
	server.Config.Handler = provider.Handler()
	server.Start()
	return server.Close, nil
}

// testEnv is the environment the service under test reads secrets from.
func testEnv(name string) string {
	switch name {
	case "DATABASE_URL":
		return databaseURL
	case "SWITCHYARD_ADMIN_TOKEN":
		return testAdminToken
	case "SWITCHYARD_SERVICE_TOKEN":
		return testServiceToken
	case "SWITCHYARD_LOGIN_ISSUER_URL":
		return companyLoginURL
	case "SWITCHYARD_LOGIN_CLIENT_ID":
		return companylogin.ClientID
	case "SWITCHYARD_LOGIN_CLIENT_SECRET":
		return companylogin.ClientSecret
	case "SWITCHYARD_PUBLIC_URL":
		return publicURL
	default:
		return ""
	}
}

// openDatabase connects to the e2e database, to check what the service wrote.
func openDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// reply is an HTTP response, read in full.
type reply struct {
	code int
	body string
}

// decoded is the reply's JSON body.
func (r reply) decoded(t *testing.T) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(r.body), &body), r.body)
	return body
}

// testClient is the e2e tests' HTTP client: a stuck call fails its test
// within requestTimeout instead of holding the suite until its deadline.
var testClient = &http.Client{Timeout: requestTimeout} //nolint:gochecknoglobals // shared, safe for concurrent use

// get sends a GET with token as the bearer token (none if empty). A
// connection error returns the zero reply, so eventual checks can poll.
func get(t *testing.T, token, url string) reply {
	t.Helper()
	return send(t, token, http.MethodGet, url, "")
}

// send sends a request with token as the bearer token (none if empty). A
// connection error returns the zero reply, so eventual checks can poll.
func send(t *testing.T, token, method, url, body string) reply {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := testClient.Do(request)
	if err != nil {
		t.Logf("%s %s: %v", method, url, err)
		return reply{}
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return reply{code: response.StatusCode, body: string(data)}
}

// admin calls the admin API of the service TestMain started.
func admin(t *testing.T, method, path, body string) reply {
	t.Helper()
	return send(t, testAdminToken, method, serviceURL+path, body)
}

// waitHealthy polls baseURL/health until it answers 200, Run returns
// (on done), or startupWait passes.
func waitHealthy(baseURL string, done <-chan error) error {
	deadline := time.NewTimer(startupWait)
	defer deadline.Stop()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for !healthy(baseURL) {
		select {
		case err := <-done:
			return fmt.Errorf("%w: %w", errRunStopped, err)
		case <-deadline.C:
			return fmt.Errorf("no healthy answer from %s within %s", baseURL, startupWait)
		case <-ticker.C:
		}
	}
	return nil
}

// healthy reports whether baseURL/health answers 200.
func healthy(baseURL string) bool {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+"/health", nil)
	if err != nil {
		return false
	}
	response, err := testClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// startService runs another instance of the service, with the config at
// path, until the test ends, when it requires a clean shutdown. It returns
// the base URL.
func startService(t *testing.T, port, path string, logs io.Writer) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, logs, []string{"-config", path}, testEnv) }()
	baseURL := "http://127.0.0.1:" + port
	require.NoError(t, waitHealthy(baseURL, done))
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err, "Run returns nil after a clean shutdown")
		case <-time.After(waitFor):
			t.Error("Run did not stop after cancel")
		}
	})
	return baseURL
}

// shipped is the path of a profile's config file in the repository.
func shipped(profile string) string {
	return filepath.Join("..", "..", "resources", "config", "configuration-"+profile+".yaml")
}

// writeConfig writes a config file and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "configuration-test.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// freePort returns a port nothing listens on.
func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	return port
}

// onPort is a shipped profile moved to port, with pprof off and the e2e
// Kafka broker (the database comes from DATABASE_URL in testEnv).
func onPort(t *testing.T, profile, port string) string {
	t.Helper()
	content, err := os.ReadFile(shipped(profile))
	require.NoError(t, err)
	config := regexp.MustCompile(`(?m)^(\s*port:).*$`).ReplaceAllString(string(content), "${1} "+port)
	config = regexp.MustCompile(`(?m)^(\s*debug_port:).*$`).ReplaceAllString(config, "${1} 0")
	return regexp.MustCompile(`(?m)^(\s*brokers:).*$`).ReplaceAllString(config, "${1} ["+kafkaBroker+"]")
}

func TestE2E_ShippedConfigsAreValid(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	startService(t, port, writeConfig(t, onPort(t, "local", port)), io.Discard)
}

func TestE2E_LogsWithTheConfiguredNameAndNoSecrets(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	config := strings.Replace(onPort(t, "test", port), "name: team-manager", "name: team-manager-e2e", 1)
	config = strings.Replace(config, "level: warn", "level: info", 1)
	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	args := []string{"-config", writeConfig(t, config)}
	go func() { done <- main.Run(ctx, &logs, args, testEnv) }()
	require.NoError(t, waitHealthy("http://127.0.0.1:"+port, done))
	cancel()
	require.NoError(t, <-done)

	var listening map[string]any // read only after Run returned
	for line := range bytes.Lines(logs.Bytes()) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal(line, &entry))
		if entry["msg"] == "listening" {
			listening = entry
		}
	}
	require.NotNil(t, listening, logs.String())
	assert.Equal(t, "team-manager-e2e", listening["service"])
	for _, secret := range []string{testAdminToken, testServiceToken, databaseURL} {
		assert.NotContains(t, logs.String(), secret, "secrets are never logged")
	}
}

func TestE2E_RejectsBadConfig(t *testing.T) {
	t.Parallel()
	valid := onPort(t, "test", "8080")
	configFile := func(content string) []string { return []string{"-config", writeConfig(t, content)} }
	replaced := func(old, replacement string) []string {
		return configFile(strings.Replace(valid, old, replacement, 1))
	}
	weak := func(variable string) func(string) string {
		return func(name string) string {
			if name == variable {
				return "short"
			}
			return testEnv(name)
		}
	}
	tests := map[string]struct {
		args    []string
		getenv  func(string) string
		wantErr string
	}{
		"missing file":   {args: []string{"-config", filepath.Join(t.TempDir(), "absent.yaml")}, wantErr: "read config"},
		"unknown key":    {args: configFile(valid + "providers: []\n"), wantErr: "providers"},
		"no name":        {args: replaced("name: team-manager", "name: \"\""), wantErr: "service.name"},
		"bad level":      {args: replaced("level: warn", "level: loud"), wantErr: "log.level"},
		"no port":        {args: replaced("port: 8080", "port: 0"), wantErr: "server.port"},
		"bad drain":      {args: replaced("drain_timeout: 1s", "drain_timeout: -1s"), wantErr: "server.drain_timeout"},
		"bad traces URL": {args: replaced(`traces_url: ""`, "traces_url: tempo:4318"), wantErr: "telemetry.traces_url"},
		"bad proxy CIDR": {
			args: replaced("server:\n", "server:\n  trusted_proxies: [edge]\n"), wantErr: "server.trusted_proxies",
		},
		"no brokers": {args: replaced("brokers: ["+kafkaBroker+"]", "brokers: []"), wantErr: "kafka.brokers is required"},
		"no service token": {
			args:    replaced("service_token_env: SWITCHYARD_SERVICE_TOKEN", `service_token_env: ""`),
			wantErr: "internal_api.service_token_env is required",
		},
		"negative outbox": {
			args: replaced("batch_size: 100", "batch_size: -1"), wantErr: "outbox.batch_size must not be negative",
		},
		"pool sizes": {
			args:    replaced("min_conns: 0", "min_conns: 9"),
			wantErr: "database.min_conns must not exceed database.max_conns",
		},
		"weak admin token":   {args: configFile(valid), getenv: weak("SWITCHYARD_ADMIN_TOKEN"), wantErr: "admin_api"},
		"weak service token": {args: configFile(valid), getenv: weak("SWITCHYARD_SERVICE_TOKEN"), wantErr: "internal_api"},
		"no database url": {
			args: configFile(valid), wantErr: "DATABASE_URL",
			getenv: func(name string) string {
				if name == "DATABASE_URL" {
					return ""
				}
				return testEnv(name)
			},
		},
		"negative session": {
			args:    replaced("session_lifetime: 12h", "session_lifetime: -1h"),
			wantErr: "company_login.session_lifetime must not be negative",
		},
		"company login without its registration": {
			args: configFile(valid), wantErr: "SWITCHYARD_LOGIN_CLIENT_ID is required",
			getenv: func(name string) string {
				if name == "SWITCHYARD_LOGIN_CLIENT_ID" || name == "SWITCHYARD_LOGIN_CLIENT_SECRET" {
					return ""
				}
				return testEnv(name)
			},
		},
		"company login with a bad public URL": {
			args: configFile(valid), wantErr: `SWITCHYARD_PUBLIC_URL "localhost"`,
			getenv: func(name string) string {
				if name == "SWITCHYARD_PUBLIC_URL" {
					return "localhost"
				}
				return testEnv(name)
			},
		},
		"unknown flag":    {args: []string{"-port", "80"}, wantErr: "parse flags"},
		"stray argument":  {args: append(configFile(valid), "extra"), wantErr: "unexpected arguments"},
		"profile default": {args: nil, wantErr: "resources/config/configuration-local.yaml"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			getenv := tc.getenv
			if getenv == nil {
				getenv = testEnv
			}
			// A config that is valid by mistake would serve until stopped:
			// the timeout turns that into a failure, not a hang.
			ctx, cancel := context.WithTimeout(t.Context(), waitFor)
			defer cancel()
			err := main.Run(ctx, io.Discard, tc.args, getenv)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// TestE2E_ShutdownTurnsReadinessOffBeforeStopping: after shutdown starts,
// the service keeps serving for server.shutdown_delay with /ready at 503, so
// load balancers stop sending traffic before connections are refused; then
// Run returns nil.
func TestE2E_ShutdownTurnsReadinessOffBeforeStopping(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	config := strings.Replace(onPort(t, "test", port), "shutdown_delay: 0s", "shutdown_delay: 1s", 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	args := []string{"-config", writeConfig(t, config)}
	go func() { done <- main.Run(ctx, io.Discard, args, testEnv) }()
	baseURL := "http://127.0.0.1:" + port
	require.NoError(t, waitHealthy(baseURL, done))
	require.Equal(t, http.StatusOK, get(t, "", baseURL+"/ready").code)

	cancel()
	require.Eventually(t, func() bool {
		return get(t, "", baseURL+"/ready").code == http.StatusServiceUnavailable
	}, waitFor, tick, "/ready turns 503 once shutdown starts")
	assert.Equal(t, http.StatusOK, get(t, "", baseURL+"/health").code, "still serving during the delay")

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitFor):
		t.Fatal("Run did not stop after the shutdown delay")
	}
	assert.Equal(t, 0, get(t, "", baseURL+"/health").code, "connections are refused after shutdown")
}

// TestE2E_ServesItsDocsAndMetrics: the OpenAPI spec, Swagger UI and the
// Prometheus metrics, with team-manager's series under their usual names.
func TestE2E_ServesItsDocsAndMetrics(t *testing.T) {
	t.Parallel()
	spec := get(t, "", serviceURL+"/openapi.yaml")
	require.Equal(t, http.StatusOK, spec.code)
	assert.Contains(t, spec.body, "/internal/v1/key-snapshot")
	docs := get(t, "", serviceURL+"/docs")
	require.Equal(t, http.StatusOK, docs.code)
	assert.Contains(t, docs.body, `url: "/openapi.yaml"`, "Swagger UI loads the spec")

	metrics := get(t, "", serviceURL+"/metrics")
	require.Equal(t, http.StatusOK, metrics.code)
	for _, series := range []string{
		"switchyard_admin_auth_failures_total", "switchyard_outbox_events_published_total",
		"switchyard_http_requests_total",
	} {
		assert.Contains(t, metrics.body, series)
	}
	assert.Equal(t, http.StatusNotFound, get(t, "", serviceURL+"/v1/chat/completions").code, "the gateway is elsewhere")
}
