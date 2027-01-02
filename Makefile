# team-manager developer commands. `make help` lists them.
# Needs a POSIX shell: on Windows, Git Bash or WSL.

SHELL := sh
GO    ?= go
COMMA := ,

# ---- Settings: override on the command line, e.g. make test RACE=-race ------

# Lowest total test coverage allowed, in percent.
COVER_MIN ?= 90
# Set to -race to run tests with the race detector (needs cgo and a C compiler).
RACE ?=
# The image's name, and the most it may weigh to download, in MB.
IMAGE        ?= team-manager
IMAGE_MAX_MB ?= 15
# sqlc, run in Docker so nobody needs it installed.
SQLC_IMAGE ?= sqlc/sqlc:1.30.0
# Packages with integration tests (//go:build integration).
INTEGRATION_PKGS = $(sort $(dir $(shell grep -rl --include='*_test.go' '^//go:build integration' internal)))
# The canonical contracts this service's copies must match.
CONTRACTS_URL ?= https://raw.githubusercontent.com/switchyard-hq/switchyard-platform/main/contracts
CONTRACTS      = events/tenancy-event.v1.json http/team-manager-internal.v1.yaml

.PHONY: help all fmt tidy docs generate lint build docker check-contracts \
	test test-integration test-e2e cover clean

# ---- Everyday ---------------------------------------------------------------

help: ## List the targets.
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/'

all: clean tidy docs lint test build ## Everything a PR needs, no Docker (coverage needs test-integration and test-e2e: make cover).

# ---- Code -------------------------------------------------------------------

fmt: ## Format the code.
	golangci-lint fmt

tidy: ## Tidy go.mod and go.sum.
	$(GO) mod tidy

docs: ## Generate api/openapi/team-manager.{yaml,json} from the swag comments in internal/infra/rest.
	$(GO) tool swag fmt -d internal/infra/rest
	$(GO) tool swag init --quiet -d internal/infra/rest -g rest.go -o api/openapi --outputTypes json,yaml
	mv api/openapi/swagger.json api/openapi/team-manager.json
	mv api/openapi/swagger.yaml api/openapi/team-manager.yaml

generate: ## Generate internal/infra/postgres/queries from resources/database (sqlc, in Docker).
	MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR):/src" -w /src $(SQLC_IMAGE) generate

lint: ## Run every linter, test files included.
	golangci-lint run --build-tags=e2e,integration

check-contracts: ## Check resources/contracts matches the canonical contracts in the switchyard-platform repo.
	@for contract in $(CONTRACTS); do \
		canonical=$$(curl -fsS --retry 3 --retry-all-errors "$(CONTRACTS_URL)/$$contract") \
			|| { echo "could not download switchyard-platform's contracts/$$contract"; exit 1; }; \
		printf '%s\n' "$$canonical" | diff -u - "resources/contracts/$$contract" \
			|| { echo "resources/contracts/$$contract differs from switchyard-platform's contracts/$$contract"; exit 1; }; \
	done; echo "contracts match"

# ---- Build ------------------------------------------------------------------

build: ## Build bin/team-manager.
	$(GO) build -trimpath -o bin/team-manager ./cmd/team-manager

docker: ## Build the image; fail if it is over IMAGE_MAX_MB.
	docker build -t $(IMAGE) .
	@size=$$(docker save $(IMAGE) | gzip -c | wc -c); \
	echo "image $(IMAGE): $$((size / 1000000)) MB to download (budget $(IMAGE_MAX_MB) MB)"; \
	test $$size -le $$(($(IMAGE_MAX_MB) * 1000000))

# ---- Tests ------------------------------------------------------------------

test: ## Unit tests; coverage data in coverage/unit.
	@rm -rf coverage/unit && mkdir -p coverage/unit
	$(GO) test $(RACE) -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/coverage/unit"

test-integration: ## Integration tests (needs Docker); coverage data in coverage/integration.
	@rm -rf coverage/integration && mkdir -p coverage/integration
	$(GO) test $(RACE) -tags=integration -cover -coverpkg=./internal/... $(addprefix ./,$(INTEGRATION_PKGS)) -args -test.gocoverdir="$(CURDIR)/coverage/integration"

test-e2e: ## End-to-end spec (needs Docker): the real service over PostgreSQL and Kafka; coverage data in coverage/e2e.
	@rm -rf coverage/e2e && mkdir -p coverage/e2e
	$(GO) test $(RACE) -tags=e2e -count=1 -cover -coverpkg=./internal/... ./cmd/team-manager/ -args -test.gocoverdir="$(CURDIR)/coverage/e2e"

cover: ## Merge the unit, integration and e2e coverage data; fail under COVER_MIN percent.
	$(GO) tool covdata textfmt -o coverage/coverage.out \
		-i=coverage/unit$(if $(wildcard coverage/integration/*),$(COMMA)coverage/integration)$(if $(wildcard coverage/e2e/*),$(COMMA)coverage/e2e)
	@$(GO) tool cover -func=coverage/coverage.out | tail -n 1 | awk -v min=$(COVER_MIN) \
		'{ total = $$NF + 0; print "coverage " total "% (minimum " min "%)"; exit total < min }'

clean: ## Remove build and coverage output.
	rm -rf bin coverage
