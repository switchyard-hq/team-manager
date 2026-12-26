//go:build integration

package postgres

import (
	"crypto/rand"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
	"github.com/switchyard-hq/team-manager/internal/platform"
	"github.com/switchyard-hq/team-manager/resources/database"
)

func newTeam(t *testing.T, slug string) *tenancy.Team {
	t.Helper()
	team, err := tenancy.NewTeam(uuid.NewString(), slug, "Team "+slug, tenancy.Limits{RPS: 20, Burst: 40}, 1_000, testNow)
	require.NoError(t, err)
	return team
}

func newKey(t *testing.T, teamID string, expiresAt time.Time) *tenancy.APIKey {
	t.Helper()
	key, _, err := tenancy.GenerateKey(uuid.NewString(), teamID, "ci", testNow, expiresAt, rand.Reader)
	require.NoError(t, err)
	return key
}

// migrationCount is how many migrations the binary carries.
func migrationCount(t *testing.T) int {
	t.Helper()
	files, err := fs.Glob(database.Migrations(), "*.sql")
	require.NoError(t, err)
	return len(files)
}

// auditActions lists the audit log's actions, oldest first.
func auditActions(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT actor || ':' || action FROM audit_events ORDER BY id")
	require.NoError(t, err)
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action string
		require.NoError(t, rows.Scan(&action))
		actions = append(actions, action)
	}
	require.NoError(t, rows.Err())
	return actions
}

func TestMigratePostgres_RunsOnlyNewMigrations(t *testing.T) {
	t.Parallel()
	pool := newPool(t) // a clone of the migrated template

	applied, err := platform.MigratePostgres(t.Context(), pool, database.Migrations())
	require.NoError(t, err)
	assert.Zero(t, applied, "every migration is already recorded")

	var version int64
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT max(version_id) FROM migrations WHERE is_applied").Scan(&version))
	assert.Equal(t, int64(migrationCount(t)), version)
}

// TestMigratePostgres_ReplicasStartingTogether: replicas starting at once
// on an empty database migrate it exactly once; the others wait on the
// lock, then find nothing left to do.
func TestMigratePostgres_ReplicasStartingTogether(t *testing.T) {
	t.Parallel()
	name := "empty_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	admin, err := pgxpool.New(t.Context(), maintenanceDSN())
	require.NoError(t, err)
	defer admin.Close()
	_, err = admin.Exec(t.Context(), "CREATE DATABASE "+name+" TEMPLATE template0")
	require.NoError(t, err)
	dsn := strings.Replace(templateDSN, "/"+templateDatabase+"?", "/"+name+"?", 1)

	const replicas = 4
	applied := make([]int, replicas)
	errs := make([]error, replicas)
	var started sync.WaitGroup
	for i := range replicas {
		started.Go(func() {
			pool, err := pgxpool.New(t.Context(), dsn)
			if err != nil {
				errs[i] = err
				return
			}
			defer pool.Close()
			applied[i], errs[i] = platform.MigratePostgres(t.Context(), pool, database.Migrations())
		})
	}
	started.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	total := 0
	for _, n := range applied {
		total += n
	}
	assert.Equal(t, migrationCount(t), total, "each migration ran once")
}

func TestOpenPostgres_UnreachableServer(t *testing.T) {
	t.Parallel()
	_, err := platform.OpenPostgres(t.Context(),
		platform.Secret("postgres://u:p@127.0.0.1:1/db?connect_timeout=1"), platform.PostgresPool{MaxConns: 1})
	require.Error(t, err)
}

func TestRepository_RecordAuthFailure(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	require.NoError(t, NewRepository(pool).RecordAuthFailure(t.Context(), "203.0.113.7", testNow))
	assert.Equal(t, []string{"203.0.113.7:admin.auth_failed"}, auditActions(t, pool))
}

func TestRepository_AddAndLoadTeams(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	repo := NewRepository(pool)
	first, second := newTeam(t, "alpha"), newTeam(t, "bravo")
	require.NoError(t, repo.AddTeam(t.Context(), first, "admin"))
	require.NoError(t, repo.AddTeam(t.Context(), second, "admin"))

	loaded, err := repo.Team(t.Context(), first.ID())
	require.NoError(t, err)
	assert.Equal(t, first.State(), loaded.State())

	teams, err := repo.Teams(t.Context())
	require.NoError(t, err)
	require.Len(t, teams, 2)
	assert.ElementsMatch(t, []string{"alpha", "bravo"}, []string{teams[0].Slug(), teams[1].Slug()})
	assert.Equal(t, []string{"admin:team.created", "admin:team.created"}, auditActions(t, pool))
}

func TestRepository_DuplicateSlugIsTaken(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	repo := NewRepository(pool)
	require.NoError(t, repo.AddTeam(t.Context(), newTeam(t, "alpha"), "admin"))

	err := repo.AddTeam(t.Context(), newTeam(t, "alpha"), "admin")
	require.ErrorIs(t, err, teamadmin.ErrSlugTaken)
	assert.Len(t, auditActions(t, pool), 1, "the failed write saved nothing")
}

func TestRepository_MissingRowsAreNotFound(t *testing.T) {
	t.Parallel()
	repo := NewRepository(newPool(t))
	missing := uuid.NewString()

	_, err := repo.Team(t.Context(), missing)
	require.ErrorIs(t, err, teamadmin.ErrTeamNotFound)
	_, err = repo.UpdateTeam(t.Context(), missing, "admin", func(*tenancy.Team) error { return nil })
	require.ErrorIs(t, err, teamadmin.ErrTeamNotFound)
	_, err = repo.UpdateKey(t.Context(), missing, "admin", func(*tenancy.APIKey) error { return nil })
	require.ErrorIs(t, err, teamadmin.ErrKeyNotFound)
	err = repo.AddKey(t.Context(), newKey(t, missing, time.Time{}), "admin")
	require.ErrorIs(t, err, teamadmin.ErrTeamNotFound)
}

func TestRepository_UpdateTeamSavesOnlyOnSuccess(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	repo := NewRepository(pool)
	team := newTeam(t, "alpha")
	require.NoError(t, repo.AddTeam(t.Context(), team, "admin"))

	updated, err := repo.UpdateTeam(t.Context(), team.ID(), "ops", func(team *tenancy.Team) error {
		require.NoError(t, team.UpdateLimits(tenancy.Limits{RPS: 50, Burst: 100}, testNow))
		return team.Archive(testNow)
	})
	require.NoError(t, err)
	assert.True(t, updated.Archived())

	_, err = repo.UpdateTeam(t.Context(), team.ID(), "ops", func(team *tenancy.Team) error {
		return team.SetBudget(5, testNow) // archived: refused
	})
	require.ErrorIs(t, err, tenancy.ErrTeamArchived)

	loaded, err := repo.Team(t.Context(), team.ID())
	require.NoError(t, err)
	assert.Equal(t, tenancy.Limits{RPS: 50, Burst: 100}, loaded.Limits())
	assert.Equal(t, int64(1_000), loaded.BudgetMicros())
	assert.Equal(t, testNow, loaded.ArchivedAt())
	assert.Equal(t, []string{"admin:team.created", "ops:team.limits_changed", "ops:team.archived"}, auditActions(t, pool))
}

func TestRepository_KeysRoundTrip(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	repo := NewRepository(pool)
	team := newTeam(t, "alpha")
	require.NoError(t, repo.AddTeam(t.Context(), team, "admin"))
	key := newKey(t, team.ID(), testNow.Add(24*time.Hour))
	require.NoError(t, repo.AddKey(t.Context(), key, "admin"))

	revoked, err := repo.UpdateKey(t.Context(), key.ID(), "admin", func(key *tenancy.APIKey) error {
		return key.Revoke(testNow)
	})
	require.NoError(t, err)
	assert.Equal(t, testNow, revoked.RevokedAt())

	keys, err := repo.Keys(t.Context(), team.ID())
	require.NoError(t, err)
	require.Len(t, keys, 1)
	assert.Equal(t, revoked.State(), keys[0].State())
	assert.Equal(t, []string{"admin:team.created", "admin:key.issued", "admin:key.revoked"}, auditActions(t, pool))
}

func TestRepository_ConcurrentUpdatesDoNotLoseWrites(t *testing.T) {
	t.Parallel()
	repo := NewRepository(newPool(t))
	team := newTeam(t, "alpha")
	require.NoError(t, repo.AddTeam(t.Context(), team, "admin"))

	const writers = 10
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for range writers {
		wg.Go(func() {
			_, err := repo.UpdateTeam(t.Context(), team.ID(), "admin", func(team *tenancy.Team) error {
				return team.SetBudget(team.BudgetMicros()+1, testNow)
			})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	loaded, err := repo.Team(t.Context(), team.ID())
	require.NoError(t, err)
	assert.Equal(t, int64(1_000+writers), loaded.BudgetMicros(), "row locks serialise the updates")
}

func TestRepository_CredentialsAreOnlyActiveKeys(t *testing.T) {
	t.Parallel()
	repo := NewRepository(newPool(t))
	ctx := t.Context()
	active, archived := newTeam(t, "active"), newTeam(t, "archived")
	require.NoError(t, repo.AddTeam(ctx, active, "admin"))
	require.NoError(t, repo.AddTeam(ctx, archived, "admin"))

	valid := newKey(t, active.ID(), time.Time{})
	revoked := newKey(t, active.ID(), time.Time{})
	ofArchived := newKey(t, archived.ID(), time.Time{})
	expired := tenancy.RehydrateKey(tenancy.KeyState{ // expired by the database clock
		ID: uuid.NewString(), TeamID: active.ID(), Name: "old", Hash: tenancy.HashKey("sk-sy-old"),
		Prefix: "sk-sy-old", CreatedAt: time.Now().Add(-2 * time.Hour), ExpiresAt: time.Now().Add(-time.Hour),
	})
	for _, key := range []*tenancy.APIKey{valid, revoked, ofArchived, expired} {
		require.NoError(t, repo.AddKey(ctx, key, "admin"))
	}
	_, err := repo.UpdateKey(ctx, revoked.ID(), "admin", func(key *tenancy.APIKey) error { return key.Revoke(testNow) })
	require.NoError(t, err)
	_, err = repo.UpdateTeam(ctx, archived.ID(), "admin", func(team *tenancy.Team) error { return team.Archive(testNow) })
	require.NoError(t, err)

	credentials, err := repo.Credentials(ctx)
	require.NoError(t, err)
	assert.Equal(t, []keysnapshot.Credential{{
		KeyID: valid.ID(), KeyHash: valid.Hash(),
		Team: keysnapshot.Team{
			ID: active.ID(), Slug: "active", Limits: tenancy.Limits{RPS: 20, Burst: 40}, BudgetMicros: 1_000,
		},
	}}, credentials)
}
