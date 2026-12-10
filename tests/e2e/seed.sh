#!/usr/bin/env bash
# Seed drill: from an empty database (`make reset up`), the dashboard API
# shows the demo seed within LIMIT seconds (5) of the web app being healthy:
# every drone (the simulator's plus the 10 Offline ones), the 10 seeded
# Offline drones Offline, and the Warning drones' Active motor_overheat
# alerts (with their Acknowledged low_battery ones). With E2E_NO_UP=1 (make
# e2e-only) it checks the stack that is up, which must have been freshly
# seeded (make reset up): the Warning drones recover about 15 min after
# start-up.
set -euo pipefail
cd "$(dirname "$0")/../.."

limit=${LIMIT:-5}
server=${SERVER_URL:-http://localhost:8080}
web=${WEB_URL:-http://localhost:3000}
control=${CONTROL_URL:-http://localhost:9090}
IFS=, read -r -a warning <<<"${WARNING_AT_START:-drn-0007,drn-0013,drn-0021}"
offline_ids=(drn-9001 drn-9002 drn-9003 drn-9004 drn-9005 drn-9006 drn-9007 drn-9008 drn-9009 drn-9010)

say() { echo "seed: $*"; }
fail() { echo "seed: FAIL: $*" >&2; exit 1; }

[ -n "${E2E_NO_UP:-}" ] || { make reset && make up; }

# make up returns once every service is healthy; the web app's health
# check is its home page answering. A stack already up gets 30 s.
wait_until=$((SECONDS + 30))
until curl -fsS -o /dev/null "$web/" 2>/dev/null; do
  [ "$SECONDS" -lt "$wait_until" ] || fail "the web app at $web is not healthy"
  sleep 1
done
say "web app healthy; checking the seed within ${limit}s"
deadline=$((SECONDS + limit))

# The simulator's drones, as many as it runs (DRONE_COUNT), plus the 10
# seed-only Offline drones.
live=$(curl -fsS "$control/control/drones" | jq '.drones | length') || fail "no drone list from $control"
want=$((live + ${#offline_ids[@]}))
ids_json=$(printf '%s\n' "${warning[@]}" | jq -R . | jq -s .)

check() {
  local summary open
  summary=$(curl -fsS "$server/api/fleet/summary") || return 1
  open=$(curl -fsS "$server/api/alerts?status=active,acknowledged") || return 1
  total=$(jq .total <<<"$summary")
  offline=$(jq .offline <<<"$summary")
  overheat=$(jq --argjson ids "$ids_json" \
    '[.alerts[] | select(.rule == "motor_overheat" and .status == "ACTIVE" and (.drone_id as $d | $ids | index($d)))] | length' <<<"$open")
  battery=$(jq --argjson ids "$ids_json" \
    '[.alerts[] | select(.rule == "low_battery" and .status == "ACKNOWLEDGED" and (.drone_id as $d | $ids | index($d)))] | length' <<<"$open")
  # Flaky drones go Offline in their silences, 3-6 min after start-up, so
  # the fleet may count more than the seeded ten; each of those is checked
  # below.
  [ "$total" = "$want" ] && [ "$offline" -ge "${#offline_ids[@]}" ] &&
    [ "$overheat" = "${#warning[@]}" ] && [ "$battery" = "${#warning[@]}" ]
}
until check; do
  [ "$SECONDS" -lt "$deadline" ] || fail "after ${limit}s: ${total:-?} drones (want $want), ${offline:-?} Offline (want at least ${#offline_ids[@]}), ${overheat:-?} Active motor_overheat and ${battery:-?} Acknowledged low_battery alerts of ${warning[*]} (want ${#warning[@]} each)"
  sleep 0.5
done

for id in "${offline_ids[@]}"; do
  status=$(curl -fsS "$server/api/drones/$id" | jq -r .drone.status) || fail "no drone $id"
  [ "$status" = OFFLINE ] || fail "$id is $status, not OFFLINE"
done
say "OK: $total drones, the ${#offline_ids[@]} seeded ones Offline, the Warning drones' ${#warning[@]} Active and ${#warning[@]} Acknowledged alerts"
