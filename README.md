# Switchyard team manager

**Who may call, how fast, and how much.** The team manager is the [Switchyard](https://github.com/switchyard-hq/switchyard) service that owns teams and their API keys: operators create teams, set their rate limits and monthly budgets, and issue and revoke their keys through the admin API. Every change is audited and published as a tenancy event, and the gateways load the active keys from its internal key-snapshot API.

[![Quality checks](https://github.com/switchyard-hq/team-manager/actions/workflows/quality-checks.yml/badge.svg)](https://github.com/switchyard-hq/team-manager/actions/workflows/quality-checks.yml)
[![Quality Gate](https://sonarcloud.io/api/project_badges/measure?project=switchyard-hq_team-manager&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=switchyard-hq_team-manager)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=switchyard-hq_team-manager&metric=coverage)](https://sonarcloud.io/summary/new_code?id=switchyard-hq_team-manager)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

## Where it sits

```text
edge (/admin/ except the ledger's reports) ──▶ team-manager ──▶ PostgreSQL (team_manager)
team-manager ──(outbox relay; Kafka: switchyard.tenancy.v1)──▶ llm-gateway
llm-gateway ──GET /internal/v1/key-snapshot──▶ team-manager
```

It talks to the other services only through these contracts, whose canonical copies live in the umbrella repo's [`contracts/`](https://github.com/switchyard-hq/switchyard/tree/main/contracts); `resources/contracts/` holds this service's copies, and CI fails if they drift (`make check-contracts`).

| Contract | Role |
|---|---|
| `events/tenancy-event.v1.json` | publishes, keyed by team ID |
| `http/team-manager-internal.v1.yaml` | serves |

## What it does

| | Behaviour | Proven by |
|---|---|---|
| Team lifecycle | Create a team, change its limits and budget, archive it; issue and revoke its keys. Each change, its audit entry and its event are saved in one transaction | `TestTeams_Lifecycle` |
| Keys stay secret | A key is shown once, when issued; only its SHA-256 hash is stored, and neither is ever published | `TestTeams_Lifecycle`, `TestTeams_ListAndReadBack` |
| Events, exactly when committed | An outbox relay publishes each change's events to Kafka in order, after the change commits | `TestTeams_Lifecycle`, `internal/infra/postgres` |
| Key snapshot | `GET /internal/v1/key-snapshot` lists keys not revoked of teams not archived, with their expiry and their team's limits and budget, behind the shared service token | `TestKeySnapshot_*` |
| Admin lockout | A wrong admin token gets 401 and is audited; too many from one IP get 429 | `TestTeams_AdminRejectsABadTokenAndAuditsIt`, `internal/infra/rest` |

## API

| Route | Auth | Use |
|---|---|---|
| `GET, POST /admin/v1/teams` | admin token | list, create teams |
| `GET, PATCH /admin/v1/teams/{id}` | admin token | read, change a team's limits and budget |
| `POST /admin/v1/teams/{id}/archive` | admin token | archive a team |
| `GET, POST /admin/v1/teams/{id}/keys` | admin token | list, issue a team's keys |
| `POST /admin/v1/keys/{id}/revoke` | admin token | revoke a key |
| `GET /internal/v1/key-snapshot` | service token | the gateways' key loader (never routed by the edge) |
| `GET /health`, `GET /ready` | none | liveness; readiness (the database answers) |
| `GET /metrics` | none | Prometheus metrics (`switchyard_admin_*`, `switchyard_outbox_*`, `switchyard_http_*`) |
| `GET /openapi.yaml`, `GET /docs` | none | the spec, generated from code (`make docs`), and Swagger UI |

## Configuration

One file per profile, `resources/config/configuration-<profile>.yaml`, picked by `PROFILE` (default `local`) or `-config <path>`. Secrets come only from the environment variables the file names:

| Variable | Holds |
|---|---|
| `DATABASE_URL` | the PostgreSQL DSN (`database.dsn_env`) |
| `SWITCHYARD_ADMIN_TOKEN` | the admin token, 32+ characters (`admin_api.admin_token_env`) |
| `SWITCHYARD_SERVICE_TOKEN` | the token the services share, 32+ characters (`internal_api.service_token_env`) |

## Development

Go 1.27 and Docker (for sqlc, integration and e2e tests). `make help` lists every target; the everyday ones:

```sh
make all              # tidy, docs, lint, unit tests, build: everything a PR needs without Docker
make test-integration # PostgreSQL and Kafka adapters against real containers
make test-e2e         # the real service, as main.go wires it, over PostgreSQL and Kafka
make cover            # unit, integration and e2e coverage merged; fails under 80%
make docker           # the image, failing over its 30 MB budget
```

Layout: `cmd/team-manager` (composition root and the e2e spec), `internal/domain/tenancy` (teams, keys, their events), `internal/app/{teamadmin,keysnapshot}`, `internal/infra/{postgres,outboxrelay,rest,metrics}`, `internal/platform` (config, secrets, logging, telemetry, servers), `resources/` (configs, migrations, queries, contract copies).

To run the whole system, use the umbrella repo's Docker Compose stack.

## License

[Apache 2.0](LICENSE)
