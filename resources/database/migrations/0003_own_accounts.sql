-- People sign in with an email and password of their own, not a company
-- account. Whoever signs up waits, with no role, until an admin accepts them.
-- Revert: drops the passwords and whoever is waiting.

-- +goose Up
-- Everyone signs in again, with a password an admin's link lets them choose.
DELETE FROM sessions;
DROP INDEX uq_people_account;
ALTER TABLE people
    DROP CONSTRAINT ck_people_account,
    DROP COLUMN account_issuer,
    DROP COLUMN account_subject,
    ALTER COLUMN role DROP NOT NULL,              -- NULL while waiting for an admin
    ADD COLUMN password_hash text,                -- Argon2id; NULL until they choose one
    ADD COLUMN password_link_hash text,           -- hex SHA-256 of the link's secret; NULL when none is open
    ADD COLUMN password_link_expires_at timestamptz,
    ADD COLUMN failed_sign_ins integer NOT NULL DEFAULT 0, -- wrong passwords in a row
    ADD COLUMN locked_until timestamptz,          -- after too many of them
    ADD CONSTRAINT ck_people_password_link CHECK ((password_link_hash IS NULL) = (password_link_expires_at IS NULL));

CREATE UNIQUE INDEX uq_people_password_link ON people (password_link_hash);

-- +goose Down
DELETE FROM sessions;
DELETE FROM people WHERE role IS NULL;
DROP INDEX uq_people_password_link;
ALTER TABLE people
    DROP CONSTRAINT ck_people_password_link,
    DROP COLUMN password_hash,
    DROP COLUMN password_link_hash,
    DROP COLUMN password_link_expires_at,
    DROP COLUMN failed_sign_ins,
    DROP COLUMN locked_until,
    ALTER COLUMN role SET NOT NULL,
    ADD COLUMN account_issuer text,
    ADD COLUMN account_subject text,
    ADD CONSTRAINT ck_people_account CHECK ((account_issuer IS NULL) = (account_subject IS NULL));
CREATE UNIQUE INDEX uq_people_account ON people (account_issuer, account_subject) WHERE removed_at IS NULL;
