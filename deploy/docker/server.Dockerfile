# syntax=docker/dockerfile:1
# Central server. Build from the repository root:
#   docker build -f deploy/docker/server.Dockerfile .
FROM golang:1.27-alpine AS build
WORKDIR /src
# Modules first, in their own layer: a source change does not download them
# again. The cache mounts keep downloaded modules and compiled packages
# between builds (and between the server and simulator images), so a change
# to one Go file recompiles only what depends on it. Nothing in the mounts
# ends up in the image.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY agent ./agent
COPY cmd ./cmd
COPY internal ./internal
COPY simulator ./simulator
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM alpine:3.23
RUN adduser -D -u 10001 app
COPY --from=build /out/server /usr/local/bin/server
# The shipped alert rules (ALERT_RULES_FILE); Compose mounts deploy/alerts.yaml
# over them, so an edit needs only a restart.
COPY deploy/alerts.yaml /config/alerts.yaml
USER app
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/server"]
