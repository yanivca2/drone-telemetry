#!/usr/bin/env bash
# Control drill (E3.5): through the simulator's control API, kill a drone and
# check its traffic stops, then revive it and check it sends again under a
# new boot_id. Expects the stack to be up (smoke.sh starts it).
set -euo pipefail

control=${CONTROL_URL:-http://localhost:9090}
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
say "OK: $drone resumed with boot $(field .boot_id "$(info)")"
