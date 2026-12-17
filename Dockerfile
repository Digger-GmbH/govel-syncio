# Multi-stage Dockerfile
FROM golang:1.22 AS builder

# Kaniko mounts the build context read-only at /workspace. A WORKDIR of
# /workspace makes `COPY . .` chown that mount and the build fails.
WORKDIR /src

COPY go.mod go.sum* ./
RUN if [ -f go.mod ]; then go mod download; fi

COPY . .

ENV CGO_ENABLED=0
# TARGETARCH is set by the Homelab Kaniko job so arm64 is cross-compiled
# on the amd64 master. Unset, the builder's own arch is used.
ARG TARGETARCH
RUN arch="${TARGETARCH:-$(go env GOARCH)}"; CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -ldflags="-s -w" -o /src/govel-syncio ./src

FROM alpine:latest

RUN apk --no-cache add ca-certificates

WORKDIR /app

COPY --from=builder /src/govel-syncio /app/govel-syncio
COPY --from=builder /src/assets /app/assets
COPY --from=builder /src/views /app/views
COPY --from=builder /src/manifest.json /app/manifest.json

RUN mkdir -p /app/data

# The host publishes only the first EXPOSE line
# (govel_plugin_system app/services/plugins/runtime_config.go).
# The HTTP proxy dials 8080 when the route has no port. Keep 8080 first.
# gRPC 50051 is dialed separately and is not published by that parser.
EXPOSE 8080
EXPOSE 50051

ENTRYPOINT ["/app/govel-syncio"]
