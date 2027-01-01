//go:build integration

package postgres

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/switchyard-hq/go-service-kit/postgrespool"
	"github.com/switchyard-hq/go-service-kit/secret"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/switchyard-hq/team-manager/resources/database"
)

// postgresImage is the server the tests run against; keep it in step with
// the switchyard-platform repo's deploy/compose.yaml.
const postgresImage = "postgres:19-alpine"

// templateDatabase is migrated once; each test clones it.
const templateDatabase = "template_team_manager"

var (
	templateDSN string     //nolint:gochecknoglobals // set once by TestMain
	cloneMu     sync.Mutex //nolint:gochecknoglobals // CREATE DATABASE ... TEMPLATE needs the template unused
)

var testNow = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a fixed clock

func TestMain(m *testing.M) {
	os.Exit(runIntegration(m))
}

// runIntegration starts PostgreSQL, migrates the template database, runs
// the tests and returns the exit code.
func runIntegration(m *testing.M) int {
	ctx := context.Background()
	container, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase(templateDatabase), tcpostgres.BasicWaitStrategies())
	if err != nil {
		fmt.Fprintln(os.Stderr, "start postgres:", err)
		return 1
	}
	defer func() { _ = container.Terminate(ctx) }()
	if templateDSN, err = container.ConnectionString(ctx, "sslmode=disable"); err != nil {
		fmt.Fprintln(os.Stderr, "postgres dsn:", err)
		return 1
	}
	pool, err := postgrespool.Open(ctx, secret.Value(templateDSN), postgrespool.Size{MaxConns: 2})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, err = postgrespool.Migrate(ctx, pool, database.Migrations())
	pool.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// maintenanceDSN points at the server's postgres database, for CREATE
// DATABASE. Never connect to the template for that: a connection open on it
// makes a parallel test's clone fail (SQLSTATE 55006).
func maintenanceDSN() string {
	return strings.Replace(templateDSN, "/"+templateDatabase+"?", "/postgres?", 1)
}

// newPool returns a pool on a fresh database cloned from the migrated
// template, closed when the test ends.
func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	maintenance, err := pgxpool.New(t.Context(), maintenanceDSN())
	require.NoError(t, err)
	defer maintenance.Close()
	cloneMu.Lock()
	_, err = maintenance.Exec(t.Context(), "CREATE DATABASE "+name+" TEMPLATE "+templateDatabase)
	cloneMu.Unlock()
	require.NoError(t, err)

	pool, err := pgxpool.New(t.Context(), strings.Replace(templateDSN, "/"+templateDatabase+"?", "/"+name+"?", 1))
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}
