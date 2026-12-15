# syntax=docker/dockerfile:1

# ---- console build -------------------------------------------------------
FROM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
# vite writes to ../internal/webui/static (see web/vite.config.ts)
RUN mkdir -p /src/internal/webui/static && npm run build

# ---- gateway build -------------------------------------------------------
FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/webui/static ./internal/webui/static
ARG GIT_SHA=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/husanpao/llmgate/internal/buildinfo.Commit=${GIT_SHA}" \
    -o /out/litegate ./cmd/litegate

# ---- runtime -------------------------------------------------------------
FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/litegate /usr/local/bin/litegate
ENV LITEGATE_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 4000
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD curl -fsS http://127.0.0.1:4000/health || exit 1
ENTRYPOINT ["litegate"]
