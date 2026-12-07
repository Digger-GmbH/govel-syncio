# Multi-stage Dockerfile
FROM golang:1.22 AS builder

WORKDIR /workspace

COPY go.mod go.sum* ./
RUN if [ -f go.mod ]; then go mod download; fi

COPY . .

ENV CGO_ENABLED=0
RUN go build -ldflags="-s -w" -o /workspace/govel-syncio ./src

FROM alpine:latest

RUN apk --no-cache add ca-certificates

WORKDIR /app

COPY --from=builder /workspace/govel-syncio /app/govel-syncio
COPY --from=builder /workspace/assets /app/assets
COPY --from=builder /workspace/views /app/views
COPY --from=builder /workspace/manifest.json /app/manifest.json

RUN mkdir -p /app/data

# The host publishes only the first EXPOSE line
# (govel_plugin_system app/services/plugins/runtime_config.go).
# The HTTP proxy dials 8080 when the route has no port. Keep 8080 first.
# gRPC 50051 is dialed separately and is not published by that parser.
EXPOSE 8080
EXPOSE 50051

ENTRYPOINT ["/app/govel-syncio"]
