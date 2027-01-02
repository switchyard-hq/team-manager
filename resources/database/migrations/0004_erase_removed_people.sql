-- Erases the email and password of everyone removed so far, as removing
-- someone does from now on. The audit log calls them by their ID instead.
-- Revert: nothing to undo; what was erased is gone for good.

-- +goose Up
-- Someone removed can have been added again with the same email: each audit
-- entry goes to whoever had it at the time.
UPDATE audit_events
SET actor = 'removed person ' || people.id
FROM people
WHERE people.removed_at IS NOT NULL
  AND audit_events.actor = people.email
  AND audit_events.occurred_at BETWEEN people.added_at AND people.removed_at;

UPDATE people
SET email = 'removed person ' || id, password_hash = NULL, password_link_hash = NULL,
    password_link_expires_at = NULL, failed_sign_ins = 0, locked_until = NULL
WHERE removed_at IS NOT NULL;

-- +goose Down
SELECT 1;
