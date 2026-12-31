# syntax=docker/dockerfile:1
#
# The team-manager image: the cmd/team-manager binary on distroless.
#
#   make docker                      build it (fails over the size budget)
#   docker build --target tests .    unit tests with the race detector
#
# To stay small, the run stage holds only the static binary and the configs.

ARG GO_VERSION=1.27

# ---- build: compile a static binary ----------------------------------------
FROM golang:${GO_VERSION} AS build
WORKDIR /src
# Modules first: this layer is reused until go.mod or go.sum change.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/team-manager ./cmd/team-manager

# ---- tests (only with --target tests): this image has a C compiler for -race
FROM build AS tests
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 go test -race -cover ./...

# ---- run: the final image, non-root -----------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot AS run
WORKDIR /app
COPY --from=build /out/team-manager ./team-manager
# PROFILE (default local) picks resources/config/configuration-<profile>.yaml.
COPY resources/config/ ./resources/config/
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/app/team-manager"]
