# Switchyard team manager

**Who may call, how fast, and how much.** The team manager is the [Switchyard](https://github.com/switchyard-hq/switchyard-platform) service that owns teams and their API keys: operators sign up and in to the console, create teams, set their rate limits and monthly budgets, and issue and revoke their keys through the admin API. Every change is audited and published as a tenancy event, and the gateways load the active keys from its internal key-snapshot API.

[![Quality checks](https://github.com/switchyard-hq/team-manager/actions/workflows/quality-checks.yml/badge.svg)](https://github.com/switchyard-hq/team-manager/actions/workflows/quality-checks.yml)
[![Quality Gate](https://sonarcloud.io/api/project_badges/measure?project=switchyard-hq_team-manager&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=switchyard-hq_team-manager)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=switchyard-hq_team-manager&metric=coverage)](https://sonarcloud.io/summary/new_code?id=switchyard-hq_team-manager)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

## Where it sits

```text
edge (/admin/ except the ledger's reports) ──▶ team-manager ──▶ PostgreSQL (team_manager)
team-manager ──(outbox relay; Kafka: switchyard.tenancy.v1)──▶ llm-gateway
llm-gateway, knowledge-base, agent-runner ──GET /internal/v1/key-snapshot──▶ team-manager
usage-ledger, knowledge-base, agent-runner ──POST /internal/v1/session-check──▶ team-manager
```

It talks to the other services only through these contracts, whose canonical copies live in the switchyard-platform repo's [`contracts/`](https://github.com/switchyard-hq/switchyard-platform/tree/main/contracts); `resources/contracts/` holds this service's copies, and CI fails if they drift (`make check-contracts`).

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
| Sign-up | Anyone can ask for access with an email and password; they get in once an admin gives them a role. The answer never says who already has an account | `TestSignUp_*` |
| Sign-in | A password starts a 12-hour session. Passwords are stored as Argon2id hashes; ten wrong ones in a row lock the account for 15 minutes. Signing in, and being refused with a known address, is audited | `TestSignIn_*` |
| Password links | An admin's link lets a person choose a first or a new password: once, within 24 hours | `TestPasswordLink_*` |
| Roles | A member or approver may look, only an admin may change anything; a new role or removal counts from the next request | `TestPeople_*` |
| Removal erases | Removing someone erases their email and password for good. The audit log keeps what they did, under *removed person* and their ID | `TestPeople_RemovingSomeoneErasesTheirPersonalData` |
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
| `GET, POST /admin/v1/people` | admin | list everyone, waiting included; give someone access before they ask |
| `PATCH /admin/v1/people/{id}`, `POST /admin/v1/people/{id}/remove` | admin | let in who is waiting or change a role; take access away and erase personal data |
| `POST /admin/v1/people/{id}/password-link` | admin | a link to choose a password with, shown once |
| `GET /admin/v1/me` | admin | who is signed in |
| `POST /admin/v1/sign-up` | none | ask for access |
| `POST /admin/v1/sign-in`, `POST /admin/v1/sign-out` | none | start and end a session |
| `POST /admin/v1/password` | a password link | choose a password |
| `POST /internal/v1/session-check` | service token | who a console session belongs to (never routed by the edge) |
| `GET /internal/v1/key-snapshot` | service token | the key loader of llm-gateway, knowledge-base and agent-runner (never routed by the edge) |
| `GET /health`, `GET /ready` | none | liveness; readiness (the database answers) |
| `GET /metrics` | none | Prometheus metrics (`switchyard_admin_*`, `switchyard_outbox_*`, `switchyard_http_*`) |
| `GET /openapi.yaml`, `GET /docs` | none | the spec, generated from code (`make docs`), and Swagger UI |

*admin* is a signed-in person's session cookie (reading: any role; changing: admins) or `Authorization: Bearer <admin token>`.

## Signing up and in

1. A person signs up in the console with their email and a password (12 characters or more). They now wait: nothing opens yet.
2. An admin gives them a role on the *People* page, or turns them down. **Check with the person first**: no email is sent, so nothing proves the address is theirs.
3. They sign in. A new role, or removing them, counts from their next request.

An admin can also add someone first and send them a password link. The same link replaces a forgotten password. Whoever has the link can sign in as that person, so send it to them privately.

The first admin signs up like anyone else and is let in with the admin token, in the console or like this:

```sh
curl -X PATCH "$PUBLIC_URL/admin/v1/people/<id>" -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' -d '{"role":"admin"}'   # the id is in GET /admin/v1/people
```

Anyone who knows an address can lock it for 15 minutes with wrong passwords. Sessions keep working meanwhile, and a password link or the admin token gets around it.

Migration `0003` ends the company sign-in of earlier versions: everyone it had let in keeps their role, and needs a password link. Migration `0004` erases the personal data of people removed earlier; it cannot be undone.

Backups made before someone was removed still hold their email, until those are deleted too.

## Configuration

One file per profile, `resources/config/configuration-<profile>.yaml`, picked by `PROFILE` (default `local`) or `-config <path>`. Secrets, and what differs per deployment, come from the environment variables the file names:

| Variable | Holds |
|---|---|
| `DATABASE_URL` | the PostgreSQL DSN (`database.dsn_env`) |
| `SWITCHYARD_ADMIN_TOKEN` | the admin token, 32+ characters (`admin_api.admin_token_env`) |
| `SWITCHYARD_PUBLIC_URL` | the URL browsers reach the edge at (`sign_in.public_url_env`); the session cookie needs https unless this is an `http` URL |
| `SWITCHYARD_SERVICE_TOKEN` | the token the services share, 32+ characters (`internal_api.service_token_env`) |

## Development

Go 1.27 and Docker (for sqlc, integration and e2e tests). `make help` lists every target; the everyday ones:

```sh
make all              # tidy, docs, lint, unit tests, build: everything a PR needs without Docker
make test-integration # PostgreSQL and Kafka adapters against real containers
make test-e2e         # the real service, as main.go wires it, over PostgreSQL and Kafka
make cover            # unit, integration and e2e coverage merged; fails under 90%
make docker           # the image, failing over its 15 MB budget
```

Layout: `cmd/team-manager` (composition root and the e2e spec), `internal/domain/{tenancy,people}` (teams, keys, their events; people and roles), `internal/app/{teamadmin,keysnapshot,peopleadmin,signin}`, `internal/infra/{postgres,passwords,outboxrelay,rest,metrics}`, `resources/` (configs, migrations, queries, contract copies). Config, secrets, logging, telemetry and servers come from [go-service-kit](https://github.com/switchyard-hq/go-service-kit).

To run the whole system, use the switchyard-platform repo's Docker Compose stack.

## License

[Apache 2.0](LICENSE)
