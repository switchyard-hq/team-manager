-- People and their sessions. Lookups use uq_people_email,
-- uq_people_password_link and the primary keys.

-- name: InsertPerson :exec
-- Saves a new person.
INSERT INTO people (id, email, role, password_hash, added_at) VALUES ($1, $2, $3, $4, $5);

-- name: UpdatePerson :exec
-- Saves a changed person (by primary key).
UPDATE people
SET email = $2, role = $3, removed_at = $4, password_hash = $5, password_link_hash = $6,
    password_link_expires_at = $7, failed_sign_ins = $8, locked_until = $9
WHERE id = $1;

-- name: PersonForUpdate :one
-- Loads a person by primary key and locks the row until the transaction ends.
SELECT id, email, role, added_at, removed_at, password_hash, password_link_hash,
       password_link_expires_at, failed_sign_ins, locked_until
FROM people
WHERE id = $1
FOR UPDATE;

-- name: RenameAuditActor :exec
-- Calls an actor something else in the whole audit log. It reads all of it:
-- only removing a person needs this.
UPDATE audit_events SET actor = sqlc.arg(new_name) WHERE actor = sqlc.arg(old_name);

-- name: People :many
-- Lists everyone who has access or waits for it, by email.
SELECT id, email, role, added_at, removed_at, password_hash, password_link_hash,
       password_link_expires_at, failed_sign_ins, locked_until
FROM people
WHERE removed_at IS NULL
ORDER BY email;

-- name: PersonByEmailForUpdate :one
-- Loads who has access, or waits for it, with this email; locks the row.
SELECT id, email, role, added_at, removed_at, password_hash, password_link_hash,
       password_link_expires_at, failed_sign_ins, locked_until
FROM people
WHERE email = $1 AND removed_at IS NULL
FOR UPDATE;

-- name: PersonByPasswordLinkForUpdate :one
-- Loads who a password link was made for; locks the row.
SELECT id, email, role, added_at, removed_at, password_hash, password_link_hash,
       password_link_expires_at, failed_sign_ins, locked_until
FROM people
WHERE password_link_hash = $1 AND removed_at IS NULL
FOR UPDATE;

-- name: PasswordHash :one
-- The password hash of the person with this email, to check a password.
SELECT password_hash FROM people WHERE email = $1 AND removed_at IS NULL;

-- name: CountWaiting :one
-- How many people wait for an admin.
SELECT count(*) FROM people WHERE role IS NULL AND removed_at IS NULL;

-- name: InsertSession :exec
-- Saves a new session.
INSERT INTO sessions (token_hash, person_id, created_at, expires_at) VALUES ($1, $2, $3, $4);

-- name: PersonBySession :one
-- Loads the person a live session belongs to.
SELECT people.id, people.email, people.role, people.added_at, people.removed_at, people.password_hash,
       people.password_link_hash, people.password_link_expires_at, people.failed_sign_ins, people.locked_until
FROM sessions
JOIN people ON people.id = sessions.person_id
WHERE sessions.token_hash = $1
  AND sessions.expires_at > sqlc.arg(now)::timestamptz
  AND people.removed_at IS NULL;

-- name: DeleteSession :exec
-- Ends one session.
DELETE FROM sessions WHERE token_hash = $1;

-- name: DeleteSessionsOfPerson :exec
-- Ends every session of a person.
DELETE FROM sessions WHERE person_id = $1;

-- name: DeleteExpiredSessions :exec
-- Clears sessions that have run out. Run at each sign-in, so the table
-- holds a few rows per person and needs no index on expires_at.
DELETE FROM sessions WHERE expires_at <= $1;
