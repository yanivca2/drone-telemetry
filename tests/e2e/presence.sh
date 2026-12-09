#!/usr/bin/env bash
# Presence drill (E6.7): kill a drone through the simulator's control API and
# check the server's API reports it Offline within OFFLINE_AFTER plus one
# presence sweep (11 s by default), then revive it and check it is Online
# again. Expects the stack to be up (smoke.sh starts it).
set -euo pipefail

server=${SERVER_URL:-http://localhost:8080}
control=${CONTROL_URL:-http://localhost:9090}
drone=${DRONE:-drn-0007}
limit=${OFFLINE_LIMIT:-11} # seconds: OFFLINE_AFTER (10 s) + PRESENCE_SWEEP_INTERVAL (1 s)

say() { echo "presence: $*"; }
fail() {
  echo "presence: FAIL: $*" >&2
  exit 1
}
status() { curl -fsS "$server/api/drones/$drone" | jq -r .drone.status; }
control() { curl -fsS -X POST "$control/control/drones/$drone/$1" >/dev/null; }
now() { perl -MTime::HiRes=time -e 'printf("%.3f\n", time)'; }

# wait_for <seconds> <status>: polls the API until the drone has status.
wait_for() {
  local deadline=$((SECONDS + $1))
  while [ "$(status 2>/dev/null || true)" != "$2" ]; do
    [ "$SECONDS" -ge "$deadline" ] && return 1
    sleep 0.25
  done
}

say "waiting for $drone to be Online"
wait_for 30 ONLINE || fail "$drone is $(status 2>/dev/null || echo unknown to the API), not ONLINE"
# Revive it whatever happens, so later drills find the fleet whole.
trap 'control revive 2>/dev/null || true' EXIT

say "killing $drone"
start=$(now)
control kill
# Poll every 0.1 s, timing each answer from when its request went out: the
# drone was Offline by then. The drill's own resolution is the 0.1 s step.
deadline=$((SECONDS + limit + 5))
while :; do
  asked=$(now)
  [ "$(status 2>/dev/null || true)" = OFFLINE ] && break
  [ "$SECONDS" -ge "$deadline" ] && fail "$drone still $(status) $((limit + 5)) s after the kill"
  sleep 0.1
done
took=$(awk -v a="$start" -v b="$asked" 'BEGIN { printf "%.2f", b - a }')
awk -v t="$took" -v l="$limit" 'BEGIN { exit !(t <= l + 0.1) }' || fail "$drone went Offline after ${took} s, want within ${limit} s"
say "$drone Offline ${took} s after the kill (limit ${limit} s)"

say "reviving $drone"
control revive
wait_for 15 ONLINE || fail "$drone still $(status) 15 s after the revive"
say "OK: $drone Online again"
