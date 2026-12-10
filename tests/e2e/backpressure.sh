#!/usr/bin/env bash
# Backpressure drill (E4.6): stop the server for 60 s while one drone's C
# kernel generator storms (log rate x250), then start the server again.
# Checks that:
#   - the stormed drone sheds DEBUG logs, and counts each drop;
#   - every ERROR and CRITICAL log of every drone arrives (the server
#     answered 2xx), with none dropped and none left behind;
#   - the simulator's memory stays flat during the outage (the rings are bounded).
#
# Why the storm is renewed every 10 s: one burst lasts 10 s at 250 x 1 event/s,
# about 2,500 records. In the generators' usual level mix over 99% are DEBUG,
# INFO or WARN, so one burst puts about 2,500 entries in the low ring, far
# from the 8,000 (80% of 10,000) at which it starts refusing DEBUG. Renewing
# the burst for the whole outage (about 15,000 records) fills it with the
# default ring sizes, so the drill shows shedding as configured for real.
#
# Expects the stack to be up (smoke.sh starts it). Uses the simulator's
# control API and the agents' counters: per level logged, sent and dropped,
# and what is buffered and in flight, all read at one moment per drone.
set -euo pipefail
cd "$(dirname "$0")/../.."

control=${CONTROL_URL:-http://localhost:9090}
server=${SERVER_ADDR:-localhost:8080}
drone=${DRONE:-drn-0003}
# QUICK=1 (make e2e-quick) shortens the outage to 20 s for local iteration. Too
# short to fill the low ring at its default size, so DEBUG shedding is then
# reported but not required.
quick=${QUICK:-}
outage=${OUTAGE_SECONDS:-$([ -n "$quick" ] && echo 20 || echo 60)}
drain=${DRAIN_SECONDS:-90}         # retries back off up to 30 s, then send the backlog
settle=${SETTLE_SECONDS:-30}       # then each drone must show an empty high ring with nothing in flight
# A flaky drone (E11.1 chaos layer) may be in a 20–40 s silence and then back
# off up to RETRY_BACKOFF_MAX (30 s) before it resends, so it gets longer.
flaky_settle=${FLAKY_SETTLE_SECONDS:-120}
# MEM_GROWTH_MAX_MB is the allowed rise of the simulator's memory during the
# outage. By default 64 MiB for the storming drone and the process, plus
# 0.1 MiB per drone: in 60 s each drone buffers about 60 frames and 300 logs,
# far from filling its rings, so the fleet grows by about that much, bounded.
max_growth=${MEM_GROWTH_MAX_MB:-}
# The stack's compose command; make e2e passes its own.
read -r -a compose <<<"${COMPOSE:-docker compose --file deploy/docker-compose.yml --env-file deploy/.env}"

say() { echo "backpressure: $*"; }
fail() {
  echo "backpressure: FAIL: $*" >&2
  exit 1
}
drones() { curl -fsS "$control/control/drones"; }
if [ -z "$max_growth" ]; then
  fleet=$(drones | jq '.drones | length') || fail "cannot list the simulator's drones at $control"
  max_growth=$((64 + fleet / 10))
fi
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
  sleep 10 # a burst lasts 10 s: renew it as it ends (see the top of this file)
done
d=$(info)
say "after the outage: buffered $(jq .counters.buffered <<<"$d"), DEBUG logged $(level "$d" DEBUG logged) dropped $(level "$d" DEBUG dropped)"
say "simulator memory: ${first} MiB at the start, peak ${peak} MiB"
[ $((peak - first)) -le "$max_growth" ] || fail "memory grew by $((peak - first)) MiB during the outage (limit $max_growth)"
if [ "$(level "$d" DEBUG dropped)" -eq 0 ]; then
  [ -n "$quick" ] || fail "$drone dropped no DEBUG log under the storm: $d"
  say "quick run: no DEBUG shed in ${outage}s (the full drill requires it)"
fi

say "starting the server again"
"${compose[@]}" start server >/dev/null
server_up

# A flaky drone (E11.1) holds about 100 items through each of its 20-40 s
# silences, whatever the outage, so only the other drones must all be below
# 100 at once; the next step still checks every flaky drone, at its own quiet
# moment.
say "waiting up to ${drain}s for the backlog"
deadline=$((SECONDS + drain))
until [ "$(drones | jq '[.drones[] | select(.scenario != "flaky") | .counters.buffered < 100] | all')" = true ]; do
  if [ "$SECONDS" -ge "$deadline" ]; then
    drones | jq -c '.drones[] | select(.scenario != "flaky" and .counters.buffered >= 100) | {drone_id, buffered: .counters.buffered}' >&2
    fail "the backlog did not drain within ${drain}s"
  fi
  sleep 2
done

# Every ERROR and CRITICAL arrived: wait until each drone's high-priority ring
# is empty and no batch is in flight, and in that same snapshot every one
# logged must have been sent, none dropped. ERRORs keep coming, so the drones
# are quiet at different moments; each is checked at its own.
# shellcheck disable=SC2016 # $c is jq's, not the shell's
status='.drones[] | .counters as $c |
  "\(.drone_id) \($c.buffered_high == 0 and $c.in_flight == 0) \(all(("ERROR", "CRITICAL");
    ($c.levels[.].dropped // 0) == 0 and ($c.levels[.].logged // 0) == ($c.levels[.].sent // 0)))"'
say "waiting up to ${settle}s (${flaky_settle}s for flaky drones) for each drone's high-priority ring and in-flight batch to be empty"
total=$(drones | jq '.drones | length')
checked=" "
start=$SECONDS
# missing <all|steady>: the drones not yet seen quiet; steady leaves out flaky ones.
missing() {
  jq -r --arg checked "$checked" --arg which "$1" '.drones[]
    | select(($checked | contains(" " + .drone_id + " ")) | not)
    | select($which == "all" or .scenario != "flaky") | .drone_id' <<<"$snapshot" | tr '\n' ' '
}
while [ "$(wc -w <<<"$checked")" -lt "$total" ]; do
  snapshot=$(drones)
  while read -r id quiet arrived; do
    [ "$quiet" = true ] || continue
    [ "$arrived" = true ] ||
      fail "$id lost ERROR or CRITICAL logs: $(jq -c --arg d "$id" '.drones[] | select(.drone_id == $d) | .counters' <<<"$snapshot")"
    if [[ $checked != *" $id "* ]]; then
      checked+="$id "
      [ "$id" = "$drone" ] && d=$(jq -c --arg d "$id" '.drones[] | select(.drone_id == $d)' <<<"$snapshot")
    fi
  done < <(jq -r "$status" <<<"$snapshot")
  if [ $((SECONDS - start)) -ge "$settle" ] && [ -n "$(missing steady)" ]; then
    fail "within ${settle}s these drones were never seen with nothing high-priority buffered or in flight: $(missing steady)"
  fi
  if [ $((SECONDS - start)) -ge "$flaky_settle" ]; then
    fail "within ${flaky_settle}s these flaky drones were never seen with nothing high-priority buffered or in flight: $(missing all)"
  fi
  sleep 0.5
done
say "OK: every ERROR and CRITICAL of all $total drones arrived; $drone sent ERROR $(level "$d" ERROR sent)/$(level "$d" ERROR logged)," \
  "CRITICAL $(level "$d" CRITICAL sent)/$(level "$d" CRITICAL logged); DEBUG dropped $(level "$d" DEBUG dropped)"
