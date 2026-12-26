// Package postgres stores team-manager's data in PostgreSQL: teams and
// their API keys (the write side of teamadmin's ports and the key
// snapshot's source), the audit log, and the outbox. Every write saves the
// aggregate, its domain events (as outbox rows) and an audit entry in one
// transaction, so an event is published exactly when its change is
// committed. The SQL lives in resources/database and is compiled by sqlc
// into the queries package.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/switchyard-hq/team-manager/internal/app/keysnapshot"
	"github.com/switchyard-hq/team-manager/internal/app/teamadmin"
	"github.com/switchyard-hq/team-manager/internal/domain/tenancy"
	"github.com/switchyard-hq/team-manager/internal/infra/postgres/queries"
)

// PostgreSQL error codes (https://www.postgresql.org/docs/current/errcodes-appendix.html).
const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
)

var (
	_ teamadmin.TeamRepository = (*Repository)(nil)
	_ teamadmin.KeyRepository  = (*Repository)(nil)
	_ keysnapshot.Source       = (*Repository)(nil)
)

// Repository stores teams and keys. It is safe for concurrent use.
type Repository struct {
	pool *pgxpool.Pool
}

// NewRepository returns a repository on pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// AddTeam saves a new team with its events; a used slug is ErrSlugTaken.
func (r *Repository) AddTeam(ctx context.Context, team *tenancy.Team, actor string) error {
	return r.inTx(ctx, func(query *queries.Queries) error {
		state := team.State()
		rps, burst := limitColumns(state.Limits)
		err := query.InsertTeam(ctx, queries.InsertTeamParams{
			ID: state.ID, Slug: state.Slug, Name: state.Name, RateLimitRps: rps, RateLimitBurst: burst,
			BudgetMicros: state.BudgetMicros, CreatedAt: state.CreatedAt, ArchivedAt: nullTime(state.ArchivedAt),
		})
		if isCode(err, uniqueViolation) {
			return teamadmin.ErrSlugTaken
		}
		if err != nil {
			return fmt.Errorf("insert team %s: %w", state.ID, err)
		}
		return saveEvents(ctx, query, team.PullEvents(), actor)
	})
}

// UpdateTeam locks the team, applies change and saves it with its events.
func (r *Repository) UpdateTeam(
	ctx context.Context, id, actor string, change func(*tenancy.Team) error,
) (*tenancy.Team, error) {
	var team *tenancy.Team
	err := r.inTx(ctx, func(query *queries.Queries) error {
		row, err := query.TeamForUpdate(ctx, id)
		if err != nil {
			return notFound(err, teamadmin.ErrTeamNotFound, "load team "+id)
		}
		team = toTeam(row)
		if err := change(team); err != nil {
			return err
		}
		state := team.State()
		rps, burst := limitColumns(state.Limits)
		if err := query.UpdateTeam(ctx, queries.UpdateTeamParams{
			ID: id, RateLimitRps: rps, RateLimitBurst: burst,
			BudgetMicros: state.BudgetMicros, ArchivedAt: nullTime(state.ArchivedAt),
		}); err != nil {
			return fmt.Errorf("update team %s: %w", id, err)
		}
		return saveEvents(ctx, query, team.PullEvents(), actor)
	})
	if err != nil {
		return nil, err
	}
	return team, nil
}

// Team loads a team, or returns ErrTeamNotFound.
func (r *Repository) Team(ctx context.Context, id string) (*tenancy.Team, error) {
	row, err := queries.New(r.pool).Team(ctx, id)
	if err != nil {
		return nil, notFound(err, teamadmin.ErrTeamNotFound, "load team "+id)
	}
	return toTeam(row), nil
}

// Teams lists every team, oldest first.
func (r *Repository) Teams(ctx context.Context) ([]*tenancy.Team, error) {
	rows, err := queries.New(r.pool).Teams(ctx)
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	teams := make([]*tenancy.Team, 0, len(rows))
	for _, row := range rows {
		teams = append(teams, toTeam(row))
	}
	return teams, nil
}

// AddKey saves a new key with its events; an unknown team is ErrTeamNotFound.
func (r *Repository) AddKey(ctx context.Context, key *tenancy.APIKey, actor string) error {
	return r.inTx(ctx, func(query *queries.Queries) error {
		state := key.State()
		err := query.InsertKey(ctx, queries.InsertKeyParams{
			ID: state.ID, TeamID: state.TeamID, Name: state.Name, KeyHash: state.Hash, KeyPrefix: state.Prefix,
			CreatedAt: state.CreatedAt, ExpiresAt: nullTime(state.ExpiresAt), RevokedAt: nullTime(state.RevokedAt),
		})
		if isCode(err, foreignKeyViolation) {
			return teamadmin.ErrTeamNotFound
		}
		if err != nil {
			return fmt.Errorf("insert key %s: %w", state.ID, err)
		}
		return saveEvents(ctx, query, key.PullEvents(), actor)
	})
}

// UpdateKey locks the key, applies change and saves it with its events.
func (r *Repository) UpdateKey(
	ctx context.Context, id, actor string, change func(*tenancy.APIKey) error,
) (*tenancy.APIKey, error) {
	var key *tenancy.APIKey
	err := r.inTx(ctx, func(query *queries.Queries) error {
		row, err := query.KeyForUpdate(ctx, id)
		if err != nil {
			return notFound(err, teamadmin.ErrKeyNotFound, "load key "+id)
		}
		key = toKey(row)
		if err := change(key); err != nil {
			return err
		}
		if err := query.RevokeKey(ctx, queries.RevokeKeyParams{ID: id, RevokedAt: nullTime(key.RevokedAt())}); err != nil {
			return fmt.Errorf("update key %s: %w", id, err)
		}
		return saveEvents(ctx, query, key.PullEvents(), actor)
	})
	if err != nil {
		return nil, err
	}
	return key, nil
}

// Keys lists a team's keys, oldest first.
func (r *Repository) Keys(ctx context.Context, teamID string) ([]*tenancy.APIKey, error) {
	rows, err := queries.New(r.pool).Keys(ctx, teamID)
	if err != nil {
		return nil, fmt.Errorf("list keys of team %s: %w", teamID, err)
	}
	keys := make([]*tenancy.APIKey, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, toKey(row))
	}
	return keys, nil
}

// Credentials reads every active key with its team, for the key snapshot
// the gateways load.
func (r *Repository) Credentials(ctx context.Context) ([]keysnapshot.Credential, error) {
	rows, err := queries.New(r.pool).ActiveCredentials(ctx)
	if err != nil {
		return nil, fmt.Errorf("load active credentials: %w", err)
	}
	credentials := make([]keysnapshot.Credential, 0, len(rows))
	for _, row := range rows {
		credentials = append(credentials, keysnapshot.Credential{
			KeyID: row.KeyID, KeyHash: row.KeyHash, ExpiresAt: row.ExpiresAt,
			Team: keysnapshot.Team{
				ID: row.TeamID, Slug: row.Slug, BudgetMicros: row.BudgetMicros,
				Limits: tenancy.Limits{RPS: int(row.RateLimitRps), Burst: int(row.RateLimitBurst)},
			},
		})
	}
	return credentials, nil
}

// authFailedAction is the audit action of a rejected admin token.
const authFailedAction = "admin.auth_failed"

// RecordAuthFailure audits a rejected admin token from clientIP.
func (r *Repository) RecordAuthFailure(ctx context.Context, clientIP string, at time.Time) error {
	if err := queries.New(r.pool).InsertAuditEvent(ctx, queries.InsertAuditEventParams{
		Actor: clientIP, Action: authFailedAction, OccurredAt: at,
	}); err != nil {
		return fmt.Errorf("audit failed login from %s: %w", clientIP, err)
	}
	return nil
}

// inTx runs fn in a transaction, committed when fn returns nil.
func (r *Repository) inTx(ctx context.Context, fn func(*queries.Queries) error) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error { //nolint:wrapcheck // fn's errors are already wrapped
		return fn(queries.New(tx))
	})
}

func toTeam(row queries.Team) *tenancy.Team {
	return tenancy.RehydrateTeam(tenancy.TeamState{
		ID: row.ID, Slug: row.Slug, Name: row.Name,
		Limits:       tenancy.Limits{RPS: int(row.RateLimitRps), Burst: int(row.RateLimitBurst)},
		BudgetMicros: row.BudgetMicros, CreatedAt: row.CreatedAt.UTC(), ArchivedAt: timeOrZero(row.ArchivedAt),
	})
}

func toKey(row queries.APIKey) *tenancy.APIKey {
	return tenancy.RehydrateKey(tenancy.KeyState{
		ID: row.ID, TeamID: row.TeamID, Name: row.Name, Hash: row.KeyHash, Prefix: row.KeyPrefix,
		CreatedAt: row.CreatedAt.UTC(), ExpiresAt: timeOrZero(row.ExpiresAt), RevokedAt: timeOrZero(row.RevokedAt),
	})
}

// limitColumns converts limits to the integer columns; tenancy caps them
// far below int32's range.
func limitColumns(limits tenancy.Limits) (rps, burst int32) {
	return int32(limits.RPS), int32(limits.Burst) //nolint:gosec // bounded by tenancy.MaxRPS and MaxBurst
}

// nullTime maps the domain's zero time to SQL NULL.
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// timeOrZero maps SQL NULL to the domain's zero time.
func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

// notFound turns "no rows" into the given sentinel and wraps anything else.
func notFound(err, sentinel error, what string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return fmt.Errorf("%s: %w", what, err)
}

// isCode reports whether err is a PostgreSQL error with the given code.
func isCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}
