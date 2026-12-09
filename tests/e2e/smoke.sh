#!/usr/bin/env bash
# Smoke drill: start the stack, check the server is healthy, and wait for a
# kernel log line from the simulated drone to reach a WebSocket client.
# Everything after `make up` must happen within 30 seconds. With E2E_NO_UP=1
# (make e2e-only) it checks the stack that is already up instead.
set -euo pipefail
cd "$(dirname "$0")/../.."

limit=30
server=${SERVER_ADDR:-localhost:8080}

# Build the WebSocket client first, so compiling it does not eat into the 30 s.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/wswait" ./tests/e2e/wswait

[ -n "${E2E_NO_UP:-}" ] || make up

echo "smoke: waiting for http://$server/healthz"
deadline=$((SECONDS + limit))
until curl -fsS "http://$server/healthz" >/dev/null 2>&1; do
  if [ "$SECONDS" -ge "$deadline" ]; then
    echo "smoke: FAIL: /healthz not ready within ${limit}s" >&2
    exit 1
  fi
  sleep 1
done

remaining=$((deadline - SECONDS))
if [ "$remaining" -lt 1 ]; then
  echo "smoke: FAIL: no time left for the log line after /healthz" >&2
  exit 1
fi
echo "smoke: waiting up to ${remaining}s for a log line on ws://$server/ws"
if ! line=$("$tmp/wswait" -url "ws://$server/ws" -stream logs -timeout "${remaining}s"); then
  echo "smoke: FAIL: no log line within ${limit}s" >&2
  exit 1
fi
echo "smoke: OK: $line"
