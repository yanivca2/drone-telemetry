#!/usr/bin/env bash
# Control drill (E3.5): through the simulator's control API, kill a drone and
# check its traffic stops, then revive it and check it sends again under a
# new boot_id, and that the server stored one restart marker for it (E11.2).
# Expects the stack to be up (smoke.sh starts it).
set -euo pipefail

control=${CONTROL_URL:-http://localhost:9090}
server=${SERVER_URL:-http://localhost:8080}
drone=${DRONE:-drn-0005}

say() { echo "control: $*"; }
fail() {
  echo "control: FAIL: $*" >&2
  exit 1
}
post() { curl -fsS -X POST "$control/control/drones/$drone/$1"; }
info() { curl -fsS "$control/control/drones" | jq -c --arg d "$drone" '.drones[] | select(.drone_id == $d)'; }
field() { jq -r "$1" <<<"$2"; }

# wait_for <seconds> <jq condition on the drone's info>
wait_for() {
  local deadline=$((SECONDS + $1)) d
  while :; do
    d=$(info) && [ "$(field "$2" "$d")" = true ] && return 0
    [ "$SECONDS" -ge "$deadline" ] && return 1
    sleep 0.5
  done
}

say "waiting for $drone to send telemetry"
wait_for 30 '.state == "running" and .boot_id != null and .counters.frames_sent > 0' ||
  fail "$drone is not sending: $(info)"
old_boot=$(field .boot_id "$(info)")

say "killing $drone (boot $old_boot)"
[ "$(field .state "$(post kill)")" = killed ] || fail "kill did not leave $drone killed"
frames=$(field .counters.frames_sent "$(info)")
sleep 3 # three telemetry intervals
now=$(field .counters.frames_sent "$(info)")
[ "$now" = "$frames" ] || fail "$drone sent $((now - frames)) frames after it was killed"
say "no traffic for 3 s after the kill"

say "reviving $drone"
[ "$(field .state "$(post revive)")" = running ] || fail "revive did not leave $drone running"
wait_for 10 ".boot_id != null and .boot_id != \"$old_boot\" and .counters.frames_sent > 0" ||
  fail "$drone did not resume with a new boot_id: $(info)"
new_boot=$(field .boot_id "$(info)")
say "$drone resumed with boot $new_boot"

# markers: how many restart markers (seq -1) of the new boot are stored.
markers() {
  curl -fsS "$server/api/logs?drone_id=$drone&source=server&limit=100" |
    jq --arg b "$new_boot" '[.lines[] | select(.boot_id == $b and .seq == -1)] | length'
}
deadline=$((SECONDS + 15)) # a few telemetry intervals and the batch writer's flush
until [ "$(markers)" -ge 1 ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "no restart marker stored for $drone's boot $new_boot within 15 s"
  sleep 0.5
done
sleep 3 # later batches of the new boot must not mark it again
n=$(markers)
[ "$n" -eq 1 ] || fail "$n restart markers stored for $drone's boot $new_boot, want 1"
message=$(curl -fsS "$server/api/logs?drone_id=$drone&source=server&limit=100" |
  jq -r --arg b "$new_boot" '.lines[] | select(.boot_id == $b and .seq == -1) | "\(.level) \(.message)"')
[[ $message == "WARN drone restarted: data buffered before the restart may be lost; previous boot $old_boot, new boot $new_boot" ]] ||
  fail "restart marker reads: $message"
say "OK: $drone resumed with boot $new_boot, and one restart marker was stored"
