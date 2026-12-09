#!/usr/bin/env bash
# Ingest drill (E5.8): with the full fleet up, wait until the database holds
# telemetry from every drone the simulator runs (1,000 by default), then check
# that no telemetry frame or log line was stored twice: each (drone_id,
# boot_id, seq) appears once. Expects the stack to be up (smoke.sh starts it).
set -euo pipefail
cd "$(dirname "$0")/../.."

read -r -a compose <<<"${COMPOSE:-docker compose --file deploy/docker-compose.yml --env-file deploy/.env}"
control=${CONTROL_URL:-http://localhost:9090}
limit=${LIMIT:-120}

say() { echo "ingest: $*"; }
fail() {
  echo "ingest: FAIL: $*" >&2
  exit 1
}
sql() { "${compose[@]}" exec -T postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -XAtq -v ON_ERROR_STOP=1 -c "$1"' sh "$1"; }

drones=${DRONES:-$(curl -fsS "$control/control/drones" | jq '.drones | length')} ||
  fail "cannot list the simulator's drones at $control"
[ "$drones" -gt 0 ] || fail "the simulator runs no drones"

say "waiting up to ${limit}s for telemetry from $drones distinct drones"
deadline=$((SECONDS + limit))
while :; do
  seen=$(sql "SELECT count(DISTINCT drone_id) FROM telemetry") || seen=0
  [ "$seen" -ge "$drones" ] && break
  [ "$SECONDS" -ge "$deadline" ] && fail "telemetry from $seen of $drones drones after ${limit}s"
  sleep 2
done
say "telemetry from $seen drones after $((limit - (deadline - SECONDS)))s"

# The server's own logs use one negative seq per kind (-1 restart marker, -2
# clock skew) and may repeat for a boot at different times; only the agents'
# items must be unique by seq.
for table in telemetry "logs WHERE source <> 'server'"; do
  rows=$(sql "SELECT count(*) FROM $table")
  dups=$(sql "SELECT count(*) FROM (SELECT 1 FROM $table GROUP BY drone_id, boot_id, seq HAVING count(*) > 1) d")
  [ "$dups" = 0 ] || fail "$dups keys appear more than once in $table: $(sql "SELECT drone_id, boot_id, seq, count(*) FROM $table GROUP BY 1, 2, 3 HAVING count(*) > 1 LIMIT 5")"
  say "${table%% *}: $rows rows, no key twice"
done
say "OK"
