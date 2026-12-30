-- People and their sessions. Lookups use uq_people_email, uq_people_account
-- and the primary keys.

-- name: InsertPerson :exec
-- Saves a new person.
INSERT INTO people (id, email, role, added_at) VALUES ($1, $2, $3, $4);

-- name: UpdatePerson :exec
-- Saves a changed person (by primary key).
UPDATE people SET role = $2, account_issuer = $3, account_subject = $4, removed_at = $5 WHERE id = $1;

-- name: PersonForUpdate :one
-- Loads a person by primary key and locks the row until the transaction ends.
SELECT id, email, role, account_issuer, account_subject, added_at, removed_at
FROM people
WHERE id = $1
FOR UPDATE;

-- name: People :many
-- Lists everyone who has access, by email.
SELECT id, email, role, account_issuer, account_subject, added_at, removed_at
FROM people
WHERE removed_at IS NULL
ORDER BY email;

-- name: PersonSigningInForUpdate :one
-- Finds who an account belongs to: the person tied to it, else the person
-- with its email. Locks the row until the transaction ends.
SELECT id, email, role, account_issuer, account_subject, added_at, removed_at
FROM people
WHERE removed_at IS NULL
  AND ((account_issuer = sqlc.arg(issuer)::text AND account_subject = sqlc.arg(subject)::text)
       OR email = sqlc.arg(email)::text)
ORDER BY (account_issuer = sqlc.arg(issuer)::text AND account_subject = sqlc.arg(subject)::text) DESC NULLS LAST
LIMIT 1
FOR UPDATE;

-- name: InsertSession :exec
-- Saves a new session.
INSERT INTO sessions (token_hash, person_id, created_at, expires_at) VALUES ($1, $2, $3, $4);

-- name: PersonBySession :one
-- Loads the person a live session belongs to.
SELECT people.id, people.email, people.role, people.account_issuer, people.account_subject,
       people.added_at, people.removed_at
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
