# Switchyard team manager

**Who may call, how fast, and how much.** The team manager is the [Switchyard](https://github.com/switchyard-hq/switchyard) service that owns teams and their API keys: operators sign in with their company account, create teams, set their rate limits and monthly budgets, and issue and revoke their keys through the admin API. Every change is audited and published as a tenancy event, and the gateways load the active keys from its internal key-snapshot API.

[![Quality checks](https://github.com/switchyard-hq/team-manager/actions/workflows/quality-checks.yml/badge.svg)](https://github.com/switchyard-hq/team-manager/actions/workflows/quality-checks.yml)
[![Quality Gate](https://sonarcloud.io/api/project_badges/measure?project=switchyard-hq_team-manager&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=switchyard-hq_team-manager)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=switchyard-hq_team-manager&metric=coverage)](https://sonarcloud.io/summary/new_code?id=switchyard-hq_team-manager)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

## Where it sits

```text
edge (/admin/ except the ledger's reports) ──▶ team-manager ──▶ PostgreSQL (team_manager)
team-manager ──(outbox relay; Kafka: switchyard.tenancy.v1)──▶ llm-gateway
llm-gateway ──GET /internal/v1/key-snapshot──▶ team-manager
usage-ledger, knowledge-base ──POST /internal/v1/session-check──▶ team-manager
team-manager ──OpenID Connect──▶ the company login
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
| Company sign-in | People an admin has added sign in with their Google, Microsoft or other OpenID Connect account and get a 12-hour session; anyone else is refused and audited | `TestSignIn_*` |
| Roles | A member or approver may look, only an admin may change anything; a new role or removal counts from the next request | `TestPeople_*` |
| Audit log | Every change names the person who made it (`admin` for the admin token) | `TestSignIn_AuditLogNamesThePerson` |
| Session check | `POST /internal/v1/session-check` tells the other services who a session belongs to | `TestSessionCheck_ResponseMatchesTheContract` |
| Admin lockout | A wrong admin token gets 401 and is audited; too many from one IP get 429 | `TestTeams_AdminRejectsABadTokenAndAuditsIt`, `internal/infra/rest` |

## API

| Route | Auth | Use |
|---|---|---|
| `GET, POST /admin/v1/teams` | admin | list, create teams |
| `GET, PATCH /admin/v1/teams/{id}` | admin | read, change a team's limits and budget |
| `POST /admin/v1/teams/{id}/archive` | admin | archive a team |
| `GET, POST /admin/v1/teams/{id}/keys` | admin | list, issue a team's keys |
| `POST /admin/v1/keys/{id}/revoke` | admin | revoke a key |
| `GET, POST /admin/v1/people` | admin | list, add the people who may sign in |
| `PATCH /admin/v1/people/{id}`, `POST /admin/v1/people/{id}/remove` | admin | change a role, take access away |
| `GET /admin/v1/me` | admin | who is signed in |
| `GET /admin/v1/sign-in`, `GET /admin/v1/sign-in/callback` | none | go to the company login and come back signed in |
| `GET /admin/v1/sign-in/options`, `POST /admin/v1/sign-out` | none | whether a company login is set up; end the session |
| `POST /internal/v1/session-check` | service token | who a console session belongs to (never routed by the edge) |
| `GET /internal/v1/key-snapshot` | service token | the gateways' key loader (never routed by the edge) |
| `GET /health`, `GET /ready` | none | liveness; readiness (the database answers) |
| `GET /metrics` | none | Prometheus metrics (`switchyard_admin_*`, `switchyard_outbox_*`, `switchyard_http_*`) |
| `GET /openapi.yaml`, `GET /docs` | none | the spec, generated from code (`make docs`), and Swagger UI |

*admin* is a signed-in person's session cookie (reading: any role; changing: admins) or `Authorization: Bearer <admin token>`.

## Signing in with a company account

Works with any OpenID Connect provider. Register a web application there, with the redirect URL `<public URL>/admin/v1/sign-in/callback`, then set the `SWITCHYARD_LOGIN_*` and `SWITCHYARD_PUBLIC_URL` variables below.

| Provider | Issuer URL | Also |
|---|---|---|
| Google Workspace | `https://accounts.google.com` | an OAuth client of type *Web application* |
| Microsoft Entra ID | `https://login.microsoftonline.com/<tenant ID>/v2.0` (one tenant, not `common`) | in *Token configuration*, add the optional ID-token claims `email` and `xms_edov`, which says the address is verified |

Only people an admin has added can sign in, so add the first admin with the admin token:

```sh
curl -X POST "$PUBLIC_URL/admin/v1/people" -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' -d '{"email":"sara@example.com","role":"admin"}'
```

The first sign-in is matched by the verified email address. It ties the person to the account's permanent ID, so someone who gets the same address later does not get in. Keep the admin token for scripts and for when the company login is down.

`cmd/mock-company-login` is a stand-in that believes any email address, for tests and trying the console out.

## Configuration

One file per profile, `resources/config/configuration-<profile>.yaml`, picked by `PROFILE` (default `local`) or `-config <path>`. Secrets, and what differs per deployment, come from the environment variables the file names:

| Variable | Holds |
|---|---|
| `DATABASE_URL` | the PostgreSQL DSN (`database.dsn_env`) |
| `SWITCHYARD_ADMIN_TOKEN` | the admin token, 32+ characters (`admin_api.admin_token_env`) |
| `SWITCHYARD_LOGIN_ISSUER_URL` | the company login; unset, only the admin token works (`company_login.issuer_url_env`) |
| `SWITCHYARD_LOGIN_CLIENT_ID`, `SWITCHYARD_LOGIN_CLIENT_SECRET` | this service's registration there |
| `SWITCHYARD_PUBLIC_URL` | the URL browsers reach the edge at; with `https`, cookies are `Secure` |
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

Layout: `cmd/team-manager` (composition root and the e2e spec), `internal/domain/{tenancy,people}` (teams, keys, their events; people and roles), `internal/app/{teamadmin,keysnapshot,peopleadmin,signin}`, `internal/integrations/companylogin` (OpenID Connect), `internal/infra/{postgres,outboxrelay,rest,metrics}`, `internal/platform` (config, secrets, logging, telemetry, servers), `resources/` (configs, migrations, queries, contract copies).

To run the whole system, use the umbrella repo's Docker Compose stack.

## License

[Apache 2.0](LICENSE)
