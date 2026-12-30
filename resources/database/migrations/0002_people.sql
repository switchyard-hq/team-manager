-- The people who may use the console, and their sessions.
-- Revert: drops both tables and the audit detail.

-- +goose Up
CREATE TABLE people (
    id              uuid        NOT NULL,
    email           text        NOT NULL, -- lower case
    role            text        NOT NULL,
    account_issuer  text,                 -- NULL until the first sign-in
    account_subject text,                 -- the company login's own ID for the account
    added_at        timestamptz NOT NULL,
    removed_at      timestamptz,          -- NULL while they have access; the row stays for the audit log
    CONSTRAINT pk_people PRIMARY KEY (id),
    CONSTRAINT ck_people_role CHECK (role IN ('member', 'approver', 'admin')),
    CONSTRAINT ck_people_account CHECK ((account_issuer IS NULL) = (account_subject IS NULL))
);

-- One person per email and per account; someone removed can be added again.
CREATE UNIQUE INDEX uq_people_email ON people (email) WHERE removed_at IS NULL;
CREATE UNIQUE INDEX uq_people_account ON people (account_issuer, account_subject) WHERE removed_at IS NULL;

CREATE TABLE sessions (
    token_hash text        NOT NULL, -- hex SHA-256; the session itself is never stored
    person_id  uuid        NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    CONSTRAINT pk_sessions PRIMARY KEY (token_hash),
    CONSTRAINT fk_sessions_person FOREIGN KEY (person_id) REFERENCES people (id)
);

CREATE INDEX ix_sessions_person_id ON sessions (person_id);

-- What the action's name leaves out: the role given, why a sign-in was refused.
ALTER TABLE audit_events ADD COLUMN detail text;

-- +goose Down
ALTER TABLE audit_events DROP COLUMN detail;
DROP TABLE sessions;
DROP TABLE people;
