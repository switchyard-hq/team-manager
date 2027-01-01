//go:build integration

package postgres

import (
	"crypto/rand"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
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

// auditActions lists the audit log's actions, oldest first.
func auditActions(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT actor || ':' || action FROM audit_events ORDER BY id")
	require.NoError(t, err)
	actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return actions
}

func TestRepository_MissingRowsAreNotFound(t *testing.T) {
	t.Parallel()
	repository := NewRepository(newPool(t))
	missing := uuid.NewString()

	_, err := repository.Team(t.Context(), missing)
	require.ErrorIs(t, err, teamadmin.ErrTeamNotFound)
	_, err = repository.UpdateTeam(t.Context(), missing, "admin", func(*tenancy.Team) error { return nil })
	require.ErrorIs(t, err, teamadmin.ErrTeamNotFound)
	_, err = repository.UpdateKey(t.Context(), missing, "admin", func(*tenancy.APIKey) error { return nil })
	require.ErrorIs(t, err, teamadmin.ErrKeyNotFound)
	err = repository.AddKey(t.Context(), newKey(t, missing, time.Time{}), "admin")
	require.ErrorIs(t, err, teamadmin.ErrTeamNotFound)
}

func TestRepository_UpdateTeamSavesOnlyOnSuccess(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	repository := NewRepository(pool)
	team := newTeam(t, "alpha")
	require.NoError(t, repository.AddTeam(t.Context(), team, "admin"))

	updated, err := repository.UpdateTeam(t.Context(), team.ID(), "ops", func(team *tenancy.Team) error {
		require.NoError(t, team.UpdateLimits(tenancy.Limits{RPS: 50, Burst: 100}, testNow))
		return team.Archive(testNow)
	})
	require.NoError(t, err)
	assert.True(t, updated.Archived())

	_, err = repository.UpdateTeam(t.Context(), team.ID(), "ops", func(team *tenancy.Team) error {
		return team.SetBudget(5, testNow) // archived: refused
	})
	require.ErrorIs(t, err, tenancy.ErrTeamArchived)

	loaded, err := repository.Team(t.Context(), team.ID())
	require.NoError(t, err)
	assert.Equal(t, tenancy.Limits{RPS: 50, Burst: 100}, loaded.Limits())
	assert.Equal(t, int64(1_000), loaded.BudgetMicros())
	assert.Equal(t, testNow, loaded.ArchivedAt())
	assert.Equal(t, []string{"admin:team.created", "ops:team.limits_changed", "ops:team.archived"}, auditActions(t, pool))
}

func TestRepository_ConcurrentUpdatesDoNotLoseWrites(t *testing.T) {
	t.Parallel()
	repository := NewRepository(newPool(t))
	team := newTeam(t, "alpha")
	require.NoError(t, repository.AddTeam(t.Context(), team, "admin"))

	const writers = 10
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for range writers {
		wg.Go(func() {
			_, err := repository.UpdateTeam(t.Context(), team.ID(), "admin", func(team *tenancy.Team) error {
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
	loaded, err := repository.Team(t.Context(), team.ID())
	require.NoError(t, err)
	assert.Equal(t, int64(1_000+writers), loaded.BudgetMicros(), "row locks serialise the updates")
}

// TestRepository_ExpiredKeysAreNotCredentials: the API issues no expired
// key, so only the database clock can make one.
func TestRepository_ExpiredKeysAreNotCredentials(t *testing.T) {
	t.Parallel()
	repository := NewRepository(newPool(t))
	team := newTeam(t, "alpha")
	require.NoError(t, repository.AddTeam(t.Context(), team, "admin"))
	valid := newKey(t, team.ID(), time.Time{})
	expired := tenancy.RehydrateKey(tenancy.KeyState{
		ID: uuid.NewString(), TeamID: team.ID(), Name: "old", Hash: tenancy.HashKey("sk-sy-old"),
		Prefix: "sk-sy-old", CreatedAt: time.Now().Add(-2 * time.Hour), ExpiresAt: time.Now().Add(-time.Hour),
	})
	require.NoError(t, repository.AddKey(t.Context(), valid, "admin"))
	require.NoError(t, repository.AddKey(t.Context(), expired, "admin"))

	credentials, err := repository.Credentials(t.Context())

	require.NoError(t, err)
	require.Len(t, credentials, 1)
	assert.Equal(t, valid.ID(), credentials[0].KeyID)
}
