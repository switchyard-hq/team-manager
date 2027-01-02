//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/switchyard-hq/go-service-kit/postgrespool"

	"github.com/switchyard-hq/team-manager/internal/app/peopleadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/people"
	"github.com/switchyard-hq/team-manager/resources/database"
)

// TestMigration_ErasesPeopleRemovedEarlier: someone removed before 0004, then
// added again with the same email, keeps only what belongs to them now.
func TestMigration_ErasesPeopleRemovedEarlier(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	const before, now = "0193f1c2-9d3e-7ee2-8c5a-3f4e5d6c7b01", "0193f1c2-9d3e-7ee2-8c5a-3f4e5d6c7b02"
	_, err := pool.Exec(t.Context(), `DELETE FROM migrations WHERE version_id = 4`)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `
		INSERT INTO people (id, email, role, password_hash, added_at, removed_at) VALUES
			('`+before+`', 'omar@example.com', 'member', 'old-hash', $1, $2),
			('`+now+`', 'omar@example.com', 'admin', 'new-hash', $3, NULL)`,
		testNow, testNow.Add(time.Hour), testNow.Add(2*time.Hour))
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `
		INSERT INTO audit_events (actor, action, occurred_at) VALUES
			('omar@example.com', 'person.signed_up', $1),
			('omar@example.com', 'team.created', $2),
			('sara@example.com', 'team.created', $1)`, testNow, testNow.Add(2*time.Hour))
	require.NoError(t, err)

	_, err = postgrespool.Migrate(t.Context(), pool, database.Migrations())
	require.NoError(t, err)

	assert.Equal(t, []string{"removed person " + before, "omar@example.com new-hash"}, texts(t, pool,
		`SELECT concat_ws(' ', email, password_hash) FROM people ORDER BY id`))
	assert.Equal(t, []string{"removed person " + before, "omar@example.com", "sara@example.com"}, texts(t, pool,
		`SELECT actor FROM audit_events ORDER BY id`))
}

// TestUpdatePerson_RemovesAllOrNothing: when the audit log cannot be written,
// the person keeps their access and their data.
func TestUpdatePerson_RemovesAllOrNothing(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]string{
		"the new entry":   "action = 'person.removed'",
		"the old entries": "actor LIKE 'removed person %'",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := newPool(t)
			repository := NewRepository(pool)
			lina, err := people.SignUp(uuid.NewString(), "lina@example.com", "hash", testNow)
			require.NoError(t, err)
			require.NoError(t, repository.SignUp(t.Context(), lina))
			_, err = pool.Exec(t.Context(), "ALTER TABLE audit_events ADD CHECK (NOT ("+refused+"))")
			require.NoError(t, err)

			_, err = repository.UpdatePerson(t.Context(), lina.ID(), "sara@example.com", peopleadmin.Removed, testNow,
				func(person *people.Person) error { return person.Remove(testNow) })

			require.ErrorContains(t, err, "audit")
			assert.Equal(t, []string{"lina@example.com hash"}, texts(t, pool,
				"SELECT concat_ws(' ', email, password_hash) FROM people WHERE removed_at IS NULL"))
		})
	}
}

// texts runs a query that returns one text column.
func texts(t *testing.T, pool *pgxpool.Pool, query string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query)
	require.NoError(t, err)
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return found
}
