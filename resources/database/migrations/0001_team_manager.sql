-- Teams, their API keys, the audit trail of admin actions, and the outbox
-- that carries domain events to Kafka.
-- Naming: plural snake_case tables, snake_case columns, *_at for timestamps
-- (timestamptz, UTC), and named constraints: pk_, uq_, fk_, ck_, ix_.
-- Revert: drops the four tables.

-- +goose Up
CREATE TABLE teams (
    id               uuid        NOT NULL,
    slug             text        NOT NULL,
    name             text        NOT NULL,
    rate_limit_rps   integer     NOT NULL,
    rate_limit_burst integer     NOT NULL,
    budget_micros    bigint      NOT NULL, -- monthly budget, in micro-dollars
    created_at       timestamptz NOT NULL,
    archived_at      timestamptz,          -- NULL while active
    CONSTRAINT pk_teams PRIMARY KEY (id),
    CONSTRAINT uq_teams_slug UNIQUE (slug),
    CONSTRAINT ck_teams_rate_limit CHECK (rate_limit_rps > 0 AND rate_limit_burst >= rate_limit_rps),
    CONSTRAINT ck_teams_budget CHECK (budget_micros >= 0)
);

CREATE TABLE api_keys (
    id         uuid        NOT NULL,
    team_id    uuid        NOT NULL,
    name       text        NOT NULL,
    key_hash   text        NOT NULL, -- hex SHA-256; the key itself is never stored
    key_prefix text        NOT NULL, -- first characters, safe to show
    created_at timestamptz NOT NULL,
    expires_at timestamptz,          -- NULL: never expires
    revoked_at timestamptz,          -- NULL while not revoked
    CONSTRAINT pk_api_keys PRIMARY KEY (id),
    CONSTRAINT uq_api_keys_key_hash UNIQUE (key_hash), -- also the lookup index for authentication
    CONSTRAINT fk_api_keys_team FOREIGN KEY (team_id) REFERENCES teams (id)
);

-- Serves the foreign key and "a team's keys, oldest first" in one index.
CREATE INDEX ix_api_keys_team_id_created_at ON api_keys (team_id, created_at);

-- One row per admin action, written in the same transaction as the change.
CREATE TABLE audit_events (
    id          bigint      GENERATED ALWAYS AS IDENTITY,
    actor       text        NOT NULL, -- who acted: the admin, or the client IP of a failed login
    action      text        NOT NULL, -- an event name such as team.created, or admin.auth_failed
    team_id     uuid,
    subject_id  uuid,                 -- the team or key acted on
    occurred_at timestamptz NOT NULL,
    CONSTRAINT pk_audit_events PRIMARY KEY (id)
);

-- Domain events waiting to be published, written in the same transaction as
-- the change; the relay publishes them in id order and marks them.
CREATE TABLE outbox_messages (
    id           bigint      GENERATED ALWAYS AS IDENTITY,
    topic        text        NOT NULL,
    message_key  text        NOT NULL, -- the team ID, so a team's events stay in order
    event_type   text        NOT NULL,
    payload      jsonb       NOT NULL,
    occurred_at  timestamptz NOT NULL,
    published_at timestamptz,          -- NULL until published
    CONSTRAINT pk_outbox_messages PRIMARY KEY (id)
);

-- Partial index: holds only unpublished rows, so the relay's scan stays
-- small however many published rows accumulate.
CREATE INDEX ix_outbox_messages_unpublished ON outbox_messages (id) WHERE published_at IS NULL;

-- +goose Down
DROP TABLE outbox_messages;
DROP TABLE audit_events;
DROP TABLE api_keys;
DROP TABLE teams;
