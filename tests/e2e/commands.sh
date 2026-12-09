#!/usr/bin/env bash
# Command drill (E9.7): send commands through the dashboard API and follow
# each to its one final state:
#   1. Return to Base to a flying drone reaches Completed, and the drone's
#      telemetry then shows RETURNING;
#   2. Return to Base to a charging drone reaches Failed with the reason
#      "already charging at base", and the drone keeps charging;
#   3. a command to a killed drone reaches Timed Out, and reviving the drone
#      afterwards does not change that.
# Drones are picked from GET /control/drones by flight_status, battery_pct
# and home_m, which works at any fleet age (a fleet starts idle at base,
# flies for half an hour or more, then returns and charges). Expects the
# stack to be up (smoke.sh starts it). Takes one to a few minutes:
# COMMAND_TIMEOUT (30 s), plus, on a fleet with no drone charging, the
# flight home of the drone nearest its base.
set -euo pipefail

server=${SERVER_URL:-http://localhost:8080}
control=${CONTROL_URL:-http://localhost:9090}
# How long to wait for a drone far enough out for step 1 (a fresh fleet
# takes off within 5 minutes).
state_wait=${STATE_WAIT:-300}

say() { echo "commands: $*"; }
fail() {
  echo "commands: FAIL: $*" >&2
  exit 1
}

# first prints the first running nominal drone that the jq condition $1
# keeps, nearest home first, other than those listed in $2 (spaces), or null.
first() {
  local id
  id=$(curl -fsS "$control/control/drones" | jq -r --arg not " ${2:-} " \
    "[.drones[] | .drone_id as \$id | select(.state == \"running\" and .scenario == \"nominal\" and (\$not | contains(\" \" + \$id + \" \") | not)) | select($1)] | sort_by(.home_m) | first | .drone_id // \"null\"") ||
    fail "cannot list the drones"
  [ -n "$id" ] || fail "cannot list the drones"
  echo "$id"
}
field() { curl -fsS "$control/control/drones" | jq -r --arg d "$1" --arg f "$2" '.drones[] | select(.drone_id == $d) | .[$f]'; }
key() { cat /proc/sys/kernel/random/uuid 2>/dev/null || uuidgen; }

# send posts a command to drone $1 with body $2 and prints its ID.
send() {
  local body
  body=$(curl -fsS -X POST -H 'Content-Type: application/json' -H "Idempotency-Key: $(key)" \
    -d "$2" "$server/api/drones/$1/commands") || fail "sending $2 to $1 was refused"
  [ "$(jq -r .status <<<"$body")" = PENDING ] || fail "a new command is not Pending: $body"
  jq -r .command_id <<<"$body"
}
command_json() { curl -fsS "$server/api/commands/$1"; }

# final waits up to $2 seconds for command $1 to reach a final state and
# prints it as JSON.
final() {
  local deadline=$((SECONDS + $2)) c
  while :; do
    c=$(command_json "$1")
    case $(jq -r .status <<<"$c") in COMPLETED | FAILED | TIMED_OUT) echo "$c"; return ;; esac
    [ "$SECONDS" -ge "$deadline" ] && fail "command $1 still $(jq -r .status <<<"$c") after $2 s"
    sleep 0.5
  done
}

# charging_until waits up to $2 seconds for drone $1 to be charging.
charging_until() {
  local deadline=$((SECONDS + $2))
  until [ "$(field "$1" flight_status)" = CHARGING ]; do
    [ "$SECONDS" -ge "$deadline" ] && fail "$1 is $(field "$1" flight_status), not charging, after $2 s"
    sleep 1
  done
}

killed=""
# Whatever happens, leave every drone running for later drills.
trap '[ -n "$killed" ] && curl -fsS -X POST "$control/control/drones/$killed/revive" >/dev/null 2>&1 || true' EXIT

# 1. Return to Base to a flying drone well away from home (so it stays
# RETURNING long enough to see): Completed, then RETURNING.
deadline=$((SECONDS + state_wait))
while flying=$(first '.flight_status == "FLYING" and .home_m > 1000') && [ "$flying" = null ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "no running nominal drone flying over 1 km from home within ${state_wait} s"
  sleep 1
done
[ -n "$flying" ] || fail "cannot list the drones"
say "sending Return to Base to $flying, flying $(field "$flying" home_m | cut -d. -f1) m from home"
id=$(send "$flying" '{"type": "RETURN_TO_BASE"}')
c=$(final "$id" 30)
[ "$(jq -r .status <<<"$c")" = COMPLETED ] || fail "Return to Base to $flying ended $(jq -c . <<<"$c")"
[ "$(jq -r .delivered_at <<<"$c")" != null ] || fail "Completed without a receipt: $c"
say "command $id Completed"
deadline=$((SECONDS + 10))
until [ "$(curl -fsS "$server/api/drones/$flying" | jq -r .latest.status)" = RETURNING ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "$flying's telemetry does not show RETURNING 10 s after Completed"
  sleep 0.5
done
say "$flying's telemetry shows RETURNING"

# 2. Return to Base to a charging drone: Failed, still charging. A drone
# charging below 95 % (so it cannot finish before the command lands) if
# there is one; else one is made through the API: an idle drone below 90 %
# (already home, it charges at once), else the flying or returning drone
# nearest home, sent home and charging once it lands.
charging=$(first '.flight_status == "CHARGING" and .battery_pct < 95' "$flying")
if [ "$charging" = null ]; then
  helper=$(first '.flight_status == "IDLE" and .battery_pct < 90' "$flying")
  [ "$helper" = null ] && helper=$(first '(.flight_status == "FLYING" or .flight_status == "RETURNING") and .battery_pct < 90' "$flying")
  [ "$helper" = null ] && fail "no drone charging, and none to send home to charge"
  distance=$(field "$helper" home_m | cut -d. -f1)
  say "no drone charging; sending $helper ($(field "$helper" flight_status), ${distance} m from home) home to charge"
  if [ "$(field "$helper" flight_status)" != RETURNING ]; then
    final "$(send "$helper" '{"type": "RETURN_TO_BASE"}')" 30 >/dev/null
  fi
  charging_until "$helper" $((distance / 14 + 30)) # cruise is 14–16 m/s
  charging=$helper
fi
say "sending Return to Base to $charging, which is charging"
id=$(send "$charging" '{"type": "RETURN_TO_BASE"}')
c=$(final "$id" 30)
[ "$(jq -r .status <<<"$c")" = FAILED ] && [ "$(jq -r .detail <<<"$c")" = "already charging at base" ] ||
  fail "Return to Base to charging $charging ended $(jq -c . <<<"$c")"
[ "$(field "$charging" flight_status)" = CHARGING ] || fail "$charging is $(field "$charging" flight_status) after a refused Return to Base"
say "command $id Failed: already charging at base; $charging still charging"

# 3. A command to a killed drone: Timed Out, and still so after a revive.
victim=$(first 'true' "$flying $charging")
[ "$victim" != null ] || fail "no other running nominal drone to kill"
curl -fsS -X POST "$control/control/drones/$victim/kill" >/dev/null
killed=$victim
say "killed $victim; sending it Set Reporting Interval"
id=$(send "$victim" '{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 2000}}')
timeout=$(jq -r '((.expires_at | sub("\\.[0-9]+"; "") | fromdateiso8601) - (.created_at | sub("\\.[0-9]+"; "") | fromdateiso8601))' <<<"$(command_json "$id")")
c=$(final "$id" $((timeout + 10)))
[ "$(jq -r .status <<<"$c")" = TIMED_OUT ] || fail "the command to killed $victim ended $(jq -c . <<<"$c")"
say "command $id Timed Out after ${timeout} s"
curl -fsS -X POST "$control/control/drones/$victim/revive" >/dev/null
killed=""
# The revived drone sends again, its agent polling once more; the command stays Timed Out.
seen=$(curl -fsS "$server/api/drones/$victim" | jq -r .drone.last_seen_at)
deadline=$((SECONDS + 30))
until [ "$(curl -fsS "$server/api/drones/$victim" | jq -r .drone.last_seen_at)" != "$seen" ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "$victim sent nothing within 30 s of its revive"
  sleep 0.5
done
sleep 5 # time for a poll, a run and a report, had the drone been given the command
c=$(command_json "$id")
[ "$(jq -r .status <<<"$c")" = TIMED_OUT ] || fail "after the revive the command is $(jq -c . <<<"$c")"
say "after $victim's revive the command is still Timed Out"
say "OK"
