#!/usr/bin/env bash
# Minimal load test used as the per-milestone performance gate.
#   ./scripts/load.sh [base-url]
# Uses hey if installed, otherwise wrk; both report p50/p99 and error counts.
set -euo pipefail

BASE="${1:-http://127.0.0.1:4000}"
DURATION="${DURATION:-30s}"
CONCURRENCY="${CONCURRENCY:-50}"

echo "target: $BASE  duration: $DURATION  concurrency: $CONCURRENCY"

if command -v hey >/dev/null 2>&1; then
  for path in /api/version /health; do
    echo "== $path"
    hey -z "$DURATION" -c "$CONCURRENCY" "$BASE$path"
  done
elif command -v wrk >/dev/null 2>&1; then
  for path in /api/version /health; do
    echo "== $path"
    wrk -t4 -c"$CONCURRENCY" -d"$DURATION" --latency "$BASE$path"
  done
else
  echo "install a load generator: go install github.com/rakyll/hey@latest (or wrk)" >&2
  exit 1
fi
