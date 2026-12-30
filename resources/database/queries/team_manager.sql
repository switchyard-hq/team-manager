-- Queries name their columns (no SELECT *), so a new column never changes
-- what existing code reads, and each lookup hits an index: primary keys,
-- uq_teams_slug, ix_api_keys_team_id_created_at, ix_outbox_messages_unpublished.

-- name: InsertTeam :exec
-- Saves a new team.
INSERT INTO teams (id, slug, name, rate_limit_rps, rate_limit_burst, budget_micros, created_at, archived_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: UpdateTeam :exec
-- Saves a changed team (by primary key).
UPDATE teams
SET rate_limit_rps = $2, rate_limit_burst = $3, budget_micros = $4, archived_at = $5
WHERE id = $1;

-- name: TeamForUpdate :one
-- Loads a team by primary key and locks its row until the transaction ends.
SELECT id, slug, name, rate_limit_rps, rate_limit_burst, budget_micros, created_at, archived_at
FROM teams
WHERE id = $1
FOR UPDATE;

-- name: Team :one
-- Loads a team by primary key.
SELECT id, slug, name, rate_limit_rps, rate_limit_burst, budget_micros, created_at, archived_at
FROM teams
WHERE id = $1;

-- name: Teams :many
-- Lists every team, oldest first. Teams number in the hundreds at most, so
-- a sort beats maintaining another index.
SELECT id, slug, name, rate_limit_rps, rate_limit_burst, budget_micros, created_at, archived_at
FROM teams
ORDER BY created_at, id;

-- name: InsertKey :exec
-- Saves a new key.
INSERT INTO api_keys (id, team_id, name, key_hash, key_prefix, created_at, expires_at, revoked_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: RevokeKey :exec
-- Saves a key's revocation (by primary key); revocation is the only change a key has.
UPDATE api_keys SET revoked_at = $2 WHERE id = $1;

-- name: KeyForUpdate :one
-- Loads a key by primary key and locks its row until the transaction ends.
SELECT id, team_id, name, key_hash, key_prefix, created_at, expires_at, revoked_at
FROM api_keys
WHERE id = $1
FOR UPDATE;

-- name: Keys :many
-- Lists a team's keys, oldest first; served in order by ix_api_keys_team_id_created_at.
SELECT id, team_id, name, key_hash, key_prefix, created_at, expires_at, revoked_at
FROM api_keys
WHERE team_id = $1
ORDER BY created_at, id;

-- name: ActiveCredentials :many
-- Every key the gateway may accept, with its team: not revoked, not expired
-- (by the database clock; the snapshot checks again at request time), of a
-- team not archived. Read whole into the gateway's access
-- snapshot, so a sequential scan of api_keys is the right plan; teams are
-- joined by their primary key.
SELECT
    api_keys.id AS key_id,
    api_keys.key_hash,
    api_keys.expires_at,
    teams.id AS team_id,
    teams.slug,
    teams.rate_limit_rps,
    teams.rate_limit_burst,
    teams.budget_micros
FROM api_keys
JOIN teams ON teams.id = api_keys.team_id
WHERE api_keys.revoked_at IS NULL
  AND (api_keys.expires_at IS NULL OR api_keys.expires_at > now())
  AND teams.archived_at IS NULL;

-- name: InsertAuditEvent :exec
-- Records an admin action.
INSERT INTO audit_events (actor, action, team_id, subject_id, detail, occurred_at) VALUES ($1, $2, $3, $4, $5, $6);

-- name: InsertOutboxMessage :exec
-- Queues a domain event for publishing.
INSERT INTO outbox_messages (topic, message_key, event_type, payload, occurred_at) VALUES ($1, $2, $3, $4, $5);

-- name: UnpublishedOutboxMessages :many
-- Takes the oldest unpublished messages through the partial index and locks
-- them, skipping rows another relay holds, so replicas never send the same
-- batch at once.
SELECT id, topic, message_key, event_type, payload, occurred_at
FROM outbox_messages
WHERE published_at IS NULL
ORDER BY id
LIMIT sqlc.arg(max_rows)::integer
FOR UPDATE SKIP LOCKED;

-- name: MarkOutboxMessagesPublished :exec
-- Marks a batch as published in one statement.
UPDATE outbox_messages
SET published_at = sqlc.arg(published_at)
WHERE id = ANY(sqlc.arg(ids)::bigint[]);
