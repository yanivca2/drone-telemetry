#!/usr/bin/env bash
# Backpressure drill (E4.6): stop the server for 60 s while one drone's C
# kernel generator storms (log rate x50, renewed every 10 s), then start the
# server again. Checks that:
#   - the stormed drone sheds DEBUG logs, and counts each drop;
#   - no drone drops an ERROR or CRITICAL log, and every one logged is sent
#     (the server answered 2xx) once the backlog has drained;
#   - the simulator's memory stays flat during the outage (the rings are bounded).
# Expects the stack to be up (smoke.sh starts it). Uses the simulator's
# control API and per-level counters (logged, sent, dropped, buffered).
set -euo pipefail
cd "$(dirname "$0")/../.."

control=${CONTROL_URL:-http://localhost:9090}
server=${SERVER_ADDR:-localhost:8080}
drone=${DRONE:-drn-0003}
outage=${OUTAGE_SECONDS:-60}
drain=${DRAIN_SECONDS:-90}         # retries back off up to 30 s, then send the backlog
max_growth=${MEM_GROWTH_MAX_MB:-64} # allowed rise of the simulator's memory during the outage
# The stack's compose command; make e2e passes its own.
read -r -a compose <<<"${COMPOSE:-docker compose --file deploy/docker-compose.yml --env-file deploy/.env}"

say() { echo "backpressure: $*"; }
fail() {
  echo "backpressure: FAIL: $*" >&2
  exit 1
}
drones() { curl -fsS "$control/control/drones"; }
info() { drones | jq -c --arg d "$drone" '.drones[] | select(.drone_id == $d)'; }
level() { jq -r --arg l "$2" ".counters.levels[\$l].$3 // 0" <<<"$1"; } # level <info> <LEVEL> <logged|sent|dropped>

# The simulator container's memory use in MiB.
memory() {
  local id
  id=$("${compose[@]}" ps -q simulator)
  docker stats --no-stream --format '{{.MemUsage}}' "$id" | awk '{
    v = $1; n = v + 0; sub(/^[0-9.]+/, "", v)
    if (v == "GiB") n *= 1024; else if (v == "KiB") n /= 1024; else if (v == "B") n /= 1048576
    printf "%d\n", n }'
}

server_up() {
  local deadline=$((SECONDS + 60))
  until curl -fsS "http://$server/healthz" >/dev/null 2>&1; do
    [ "$SECONDS" -ge "$deadline" ] && fail "the server did not come back within 60 s"
    sleep 1
  done
}
# If the drill stops early, leave the server running for the drills after it.
trap '"${compose[@]}" start server >/dev/null 2>&1 || true' EXIT

say "waiting for $drone to send"
deadline=$((SECONDS + 30))
until d=$(info) && [ "$(jq -r '.state == "running" and .kernel == "c" and .counters.logs_sent > 0' <<<"$d")" = true ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "$drone is not sending kernel logs from the C generator: $d"
  sleep 1
done

say "stopping the server for ${outage}s and storming $drone"
"${compose[@]}" stop server >/dev/null
end=$((SECONDS + outage))
# sample: the simulator's memory in MiB, or fail if docker stats gave none.
sample() {
  local m
  m=$(memory)
  [[ "$m" =~ ^[0-9]+$ ]] || fail "cannot read the simulator's memory from docker stats: '$m'"
  echo "$m"
}
first=$(sample)
peak=$first
while [ "$SECONDS" -lt "$end" ]; do
  curl -fsS -X POST "$control/control/drones/$drone/burst" >/dev/null || fail "burst refused: $(info)"
  m=$(sample)
  if [ "$m" -gt "$peak" ]; then peak=$m; fi
  sleep 10
done
d=$(info)
say "after the outage: buffered $(jq .counters.buffered <<<"$d"), DEBUG logged $(level "$d" DEBUG logged) dropped $(level "$d" DEBUG dropped)"
say "simulator memory: ${first} MiB at the start, peak ${peak} MiB"
[ $((peak - first)) -le "$max_growth" ] || fail "memory grew by $((peak - first)) MiB during the outage (limit $max_growth)"
[ "$(level "$d" DEBUG dropped)" -gt 0 ] || fail "$drone dropped no DEBUG log under the storm: $d"

say "starting the server again"
"${compose[@]}" start server >/dev/null
server_up

# Drained: every drone's backlog is sent, no ERROR or CRITICAL was dropped,
# and each one logged has been sent, apart from those logged since the last
# batch, which are still in the high-priority ring.
# shellcheck disable=SC2016 # $c is jq's, not the shell's
drained='[.drones[] | .counters as $c |
  ($c.buffered < 100) and
  all(("ERROR", "CRITICAL"); ($c.levels[.].dropped // 0) == 0) and
  ([("ERROR", "CRITICAL") | ($c.levels[.].logged // 0) - ($c.levels[.].sent // 0)] | add) <= $c.buffered_high] | all'
say "waiting up to ${drain}s for the backlog"
deadline=$((SECONDS + drain))
until [ "$(drones | jq "$drained")" = true ]; do
  if [ "$SECONDS" -ge "$deadline" ]; then
    drones | jq -c '.drones[] | {drone_id, counters: {buffered: .counters.buffered, levels: .counters.levels}}' >&2
    fail "the backlog did not drain, or an ERROR or CRITICAL log was lost"
  fi
  sleep 2
done
d=$(info)
say "OK: $drone sent ERROR $(level "$d" ERROR sent)/$(level "$d" ERROR logged), CRITICAL $(level "$d" CRITICAL sent)/$(level "$d" CRITICAL logged)" \
  "(the rest still buffered: $(jq .counters.buffered_high <<<"$d") high-priority), none dropped; DEBUG dropped $(level "$d" DEBUG dropped)"
