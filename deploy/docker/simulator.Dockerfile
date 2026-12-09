# syntax=docker/dockerfile:1
# Drone simulator with the C mock kernel generator. Build from the repository root:
#   docker build -f deploy/docker/simulator.Dockerfile .
FROM alpine:3.23 AS kernel
RUN apk add --no-cache gcc musl-dev make
WORKDIR /src/kernel
# Only what the generator needs, so editing a C test does not rebuild it.
COPY kernel/Makefile kernel/*.c kernel/*.h ./
RUN make BUILD=/out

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
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/simulator ./cmd/simulator

FROM alpine:3.23
RUN adduser -D -u 10001 app && mkdir -p /tmp/kernel && chown app /tmp/kernel
COPY --from=kernel /out/mockgen /usr/local/bin/mockgen
COPY --from=build /out/simulator /usr/local/bin/simulator
USER app
ENTRYPOINT ["/usr/local/bin/simulator"]
