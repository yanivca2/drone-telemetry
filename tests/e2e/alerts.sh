#!/usr/bin/env bash
# Alert drill (E8.7): switch a nominal drone to the anomalous scenario and
# follow its first breach episode through the server's API:
#   1. exactly one Active alert opens, and its breach count grows;
#   2. acknowledging it answers 200 and Acknowledged, also the second time;
#   3. rebooting the drone mid-breach (kill, revive: a new boot_id) keeps that
#      same alert, which carries on updating;
#   4. after the episode the alert resolves by itself, and the database holds
#      exactly one alert of that drone and rule from the drill.
# Expects the stack to be up (smoke.sh starts it).
set -euo pipefail

server=${SERVER_URL:-http://localhost:8080}
control=${CONTROL_URL:-http://localhost:9090}
read -r -a compose <<<"${COMPOSE:-docker compose --file deploy/docker-compose.yml --env-file deploy/.env}"

say() { echo "alerts: $*"; }
fail() {
  echo "alerts: FAIL: $*" >&2
  exit 1
}
sql() { "${compose[@]}" exec -T postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -XAtq -v ON_ERROR_STOP=1 -c "$1"' sh "$1"; }
post() { curl -fsS -X POST "$control/control/drones/$drone/$1" ${2:+-d "$2"} >/dev/null; }
# open_alerts prints the drone's open alerts, one JSON object a line.
open_alerts() { curl -fsS "$server/api/alerts" | jq -c --arg d "$drone" '.alerts[] | select(.drone_id == $d)'; }
alert_field() { curl -fsS "$server/api/alerts" | jq -r --arg id "$1" --arg f "$2" '.alerts[] | select(.alert_id == $id) | .[$f]'; }

# A running drone on the nominal scenario, so no episode is under way and
# none is near: DRONE if set, else the first such drone.
drone=${DRONE:-$(curl -fsS "$control/control/drones" | jq -r '[.drones[] | select(.scenario == "nominal" and .state == "running")][0].drone_id')}
[ -n "$drone" ] && [ "$drone" != null ] || fail "no running nominal drone to use"
[ -z "$(open_alerts)" ] || fail "$drone already has open alerts: $(open_alerts)"
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)

# Whatever happens, leave the drone nominal and running for later drills.
trap 'post scenario "{\"scenario\": \"nominal\"}" 2>/dev/null || true; post revive 2>/dev/null || true' EXIT

say "switching $drone to anomalous; its first episode starts in about 10 s"
post scenario '{"scenario": "anomalous"}'

# 1. One Active alert, within the first episode's first minute.
deadline=$((SECONDS + 60))
while [ -z "$(open_alerts)" ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "no alert for $drone 60 s after it turned anomalous"
  sleep 0.5
done
[ "$(open_alerts | wc -l | tr -d ' ')" = 1 ] || fail "more than one open alert: $(open_alerts)"
id=$(open_alerts | jq -r .alert_id)
rule=$(open_alerts | jq -r .rule)
first=$(open_alerts | jq -r .breach_count)
[ "$(open_alerts | jq -r .status)" = ACTIVE ] || fail "the alert is $(open_alerts | jq -r .status), not ACTIVE"
say "alert $id ($rule) is Active, breach count $first"
deadline=$((SECONDS + 15))
while [ "$(alert_field "$id" breach_count)" -le "$first" ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "the breach count stayed $first for 15 s"
  sleep 0.5
done
say "breach count grows: $(alert_field "$id" breach_count)"

# 2. Acknowledge, twice.
for attempt in 1 2; do
  status=$(curl -fsS -X POST "$server/api/alerts/$id/ack" | jq -r .status)
  [ "$status" = ACKNOWLEDGED ] || fail "acknowledge $attempt answered $status"
done
say "acknowledged (twice: both 200, ACKNOWLEDGED)"

# 3. Reboot mid-breach: the same alert carries on.
before=$(alert_field "$id" breach_count)
say "rebooting $drone mid-breach (breach count $before)"
post kill
post revive
deadline=$((SECONDS + 30))
while :; do
  count=$(alert_field "$id" breach_count)
  [ -n "$count" ] && [ "$count" -gt "$before" ] && break
  [ "$SECONDS" -ge "$deadline" ] && fail "alert $id did not carry on after the reboot (now: $(open_alerts))"
  sleep 0.5
done
[ "$(open_alerts | wc -l | tr -d ' ')" = 1 ] || fail "more than one open alert after the reboot: $(open_alerts)"
[ "$(alert_field "$id" status)" = ACKNOWLEDGED ] || fail "the alert lost its acknowledgement: $(open_alerts)"
say "the same alert carries on after the reboot (breach count $count, still Acknowledged)"

# 4. No new episode; this one ends and the alert resolves by itself.
post scenario '{"scenario": "nominal"}'
deadline=$((SECONDS + 150))
while [ -n "$(open_alerts)" ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "alert $id still open 150 s later: $(open_alerts)"
  sleep 1
done
deadline=$((SECONDS + 10)) # the alert writer flushes within DB_FLUSH_INTERVAL
until [ "$(sql "SELECT status FROM alerts WHERE alert_id = '$id'")" = RESOLVED ]; do
  [ "$SECONDS" -ge "$deadline" ] && fail "alert $id is $(sql "SELECT status FROM alerts WHERE alert_id = '$id'") in the database, not RESOLVED"
  sleep 0.5
done
n=$(sql "SELECT count(*) FROM alerts WHERE drone_id = '$drone' AND rule = '$rule' AND opened_at >= '$started'::timestamptz - interval '1 minute'")
[ "$n" = 1 ] || fail "$n alerts of $drone and $rule in the database, want 1"
say "OK: alert $id resolved by itself; one alert of $drone and $rule in the database"
