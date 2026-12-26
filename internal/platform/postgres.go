package platform

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// migrationsTable records which migrations have run, one row per version.
const migrationsTable = "migrations"

// errBadDSN replaces a DSN parse error, which may contain the password.
var errBadDSN = errors.New("invalid postgres dsn")

// PostgresPool sizes a connection pool.
type PostgresPool struct {
	MaxConns int32 // most open connections
	MinConns int32 // connections kept open when idle
}

// OpenPostgres opens a pool on dsn and checks the database answers. Close
// the pool when done.
func OpenPostgres(ctx context.Context, dsn Secret, size PostgresPool) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn.Reveal())
	if err != nil {
		// The parse error can echo the DSN, password included: never wrap it.
		return nil, fmt.Errorf("parse postgres dsn: %w", errBadDSN)
	}
	config.MaxConns = size.MaxConns
	config.MinConns = size.MinConns
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return pool, nil
}

// MigratePostgres applies the goose migrations in migrations (files *.sql at
// its root) that the database has not run yet, and returns how many it ran.
// The migrations table records each applied version, so a
// restart runs only migrations added since the last one; a lock makes it
// safe for several replicas to start at once.
func MigratePostgres(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS) (int, error) {
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()              // closes the wrapper only, not the pool
	locker, err := lock.NewPostgresSessionLocker() // a Postgres advisory lock, held while migrating
	if err != nil {
		return 0, fmt.Errorf("create migration lock: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations,
		goose.WithTableName(migrationsTable), goose.WithSessionLocker(locker))
	if err != nil {
		return 0, fmt.Errorf("load migrations: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return 0, fmt.Errorf("migrate postgres: %w", err)
	}
	return len(results), nil
}
