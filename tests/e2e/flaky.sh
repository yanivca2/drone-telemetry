#!/usr/bin/env bash
# Flaky fleet drill (E11.5): run the fleet with FLEET_MIX
# nominal=85,anomalous=10,flaky=5 for FLAKY_MINUTES (10, for the nightly CI
# of plan task E13.5; make e2e runs 2, make e2e-quick 1),
# sending commands to the flaky drones all along, then check that:
#   - the chaos layer did send batches twice and hold some back, and still
#     no telemetry frame or log line of a flaky drone was stored twice (each
#     drone_id, boot_id, seq once);
#   - no drone has two open alerts for one rule, and no flaky drone (healthy,
#     only its network is not) opened one;
#   - flaky drones went Offline in their silences and came back Online;
#   - some commands to flaky drones Timed Out, and some Completed;
#   - no container restarted.
# The flaky drones' chaos (E11.1) drops, doubles, holds back and delays
# their sends, and silences them for 20-40 s every 3-6 min.
#
# Expects the stack to be up (smoke.sh starts it). Sets the mix through the
# simulator's control API; under the default SIM_SEED and FLEET_MIX that
# changes nothing. The database's unique keys and its one-open-alert index
# make the duplicate checks a backstop; the chaos counters and the alerts a
# healthy drone must not open are what a dedup or ordering bug would show.
set -euo pipefail
cd "$(dirname "$0")/../.."

control=${CONTROL_URL:-http://localhost:9090}
server=${SERVER_URL:-http://localhost:8080}
minutes=${FLAKY_MINUTES:-$([ -n "${QUICK:-}" ] && echo 1 || echo 10)} # QUICK=1 (make e2e-quick): 1 min
command_every=${COMMAND_EVERY:-10} # seconds between rounds of commands to every flaky drone
# A drone's first silence comes 3-6 min after it turns flaky: if none came
# back from one by the end, wait up to this much longer for the first.
flip_wait=${FLIP_WAIT:-360}
settle=${SETTLE:-60} # COMMAND_TIMEOUT (30 s) and a margin, for the last commands to end
read -r -a compose <<<"${COMPOSE:-docker compose --file deploy/docker-compose.yml --env-file deploy/.env}"

say() { echo "flaky: $*"; }
# api calls the server or simulator, giving up after 10 s rather than hang.
api() { curl -fsS --max-time 10 "$@"; }
fail() {
  echo "flaky: FAIL: $*" >&2
  exit 1
}
sql() { "${compose[@]}" exec -T postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -XAtq -v ON_ERROR_STOP=1 -c "$1"' sh "$1"; }
key() { cat /proc/sys/kernel/random/uuid 2>/dev/null || uuidgen; }

# containers prints each service's restart count and start time.
containers() {
  local svc id
  for svc in postgres server simulator web; do
    id=$("${compose[@]}" ps -q "$svc")
    [ -n "$id" ] || fail "service $svc is not running"
    echo "$svc $(docker inspect --format '{{.RestartCount}} {{.State.StartedAt}}' "$id")"
  done
}

# offline prints the drones the server lists Offline, one per line.
offline() {
  local cursor="" page
  while :; do
    page=$(api "$server/api/drones?status=offline${cursor:+&cursor=$cursor}") || return 1
    jq -r '.drones[].drone_id' <<<"$page"
    cursor=$(jq -r '.next_cursor // empty' <<<"$page")
    [ -n "$cursor" ] || return 0
  done
}

# chaos prints what the flaky drones' chaos layers have done so far: batches
# sent twice, batches held back, silences.
chaos() {
  api "$control/control/drones" |
    jq -r '[.drones[] | select(.scenario == "flaky") | .counters.chaos] | "\(map(.duplicated) | add // 0) \(map(.held) | add // 0) \(map(.silences) | add // 0)"'
}

# online reports whether the server lists drone $1 Online.
online() { [ "$(api "$server/api/drones/$1" | jq -r .drone.status)" = ONLINE ]; }

before=$(containers)
mix=$(api -X POST -H 'Content-Type: application/json' -d '{"nominal": 85, "anomalous": 10, "flaky": 5}' "$control/control/fleet/mix") ||
  fail "cannot set the fleet mix at $control"
say "fleet mix: $(jq -c . <<<"$mix")"
read -r -a flaky <<<"$(api "$control/control/drones" |
  jq -r '[.drones[] | select(.scenario == "flaky" and .state == "running") | .drone_id] | join(" ")')"
[ "${#flaky[@]}" -gt 0 ] || fail "no running flaky drone"
flaky_list=" ${flaky[*]} "
flaky_array="{$(
  IFS=,
  echo "${flaky[*]}"
)}"
start=$(sql "SELECT now()")
read -r dup0 held0 silences0 <<<"$(chaos)"
say "${#flaky[@]} flaky drones; running ${minutes} min from $start"

sent=0
went_offline=" " # flaky drones seen Offline, and those of them seen back: " id id "
came_back=" "
count() { wc -w <<<"$1" | tr -d ' '; }
end=$((SECONDS + minutes * 60))
next_round=$SECONDS
while [ "$SECONDS" -lt "$end" ] || { [ "$came_back" = " " ] && [ "$SECONDS" -lt $((end + flip_wait)) ]; }; do
  if [ "$SECONDS" -lt "$end" ] && [ "$SECONDS" -ge "$next_round" ]; then
    # Harmless commands: the reporting interval stays at 1 s.
    for d in "${flaky[@]}"; do
      if api -X POST -H 'Content-Type: application/json' -H "Idempotency-Key: $(key)" \
        -d '{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 1000}}' "$server/api/drones/$d/commands" |
        jq -e .command_id >/dev/null; then
        sent=$((sent + 1))
      fi
    done
    next_round=$((SECONDS + command_every))
  fi
  if now_offline=$(offline); then
    for d in $went_offline; do
      if ! grep -qx "$d" <<<"$now_offline" && [[ $came_back != *" $d "* ]] && online "$d"; then
        came_back+="$d "
      fi
    done
    while read -r d; do
      [[ -n $d && $flaky_list == *" $d "* && $went_offline != *" $d "* ]] && went_offline+="$d "
    done <<<"$now_offline"
  fi
  sleep 1
done
say "$(count "$went_offline") flaky drones went Offline, $(count "$came_back") came back Online; $sent commands sent"
[ "$came_back" != " " ] || fail "no flaky drone went Offline and came back Online"

# The last commands reach a final state within COMMAND_TIMEOUT. The drill is
# the only sender to the flaky drones meanwhile.
[ "$sent" -gt 0 ] || fail "no command was accepted"
ours="drone_id = ANY('$flaky_array') AND created_at >= '$start'"
deadline=$((SECONDS + settle))
while :; do
  open=$(sql "SELECT count(*) FROM commands WHERE $ours AND status IN ('PENDING', 'DELIVERED')") || fail "cannot read the commands"
  [ "$open" = 0 ] && break
  [ "$SECONDS" -ge "$deadline" ] && fail "$open commands still open ${settle}s after the run"
  sleep 2
done
outcome=$(sql "SELECT string_agg(status || '=' || n, ' ' ORDER BY status) FROM (SELECT status, count(*) n FROM commands WHERE $ours GROUP BY status) s")
say "commands: $outcome"
[[ $outcome == *TIMED_OUT=* ]] || fail "no command to a flaky drone Timed Out: $outcome"
[[ $outcome == *COMPLETED=* ]] || fail "no command to a flaky drone Completed: $outcome"

# The chaos was at work: batches went twice and out of order...
read -r dup1 held1 silences1 <<<"$(chaos)"
say "chaos during the run: $((dup1 - dup0)) batches sent twice, $((held1 - held0)) held back, $((silences1 - silences0)) silences"
[ $((dup1 - dup0)) -gt 0 ] && [ $((held1 - held0)) -gt 0 ] || fail "the chaos layer doubled or held back no batch"
# ...and stored nothing twice. The server's own logs use negative seqs and
# may repeat for a boot; only the agents' must not.
for table in telemetry "logs"; do
  where="drone_id = ANY('$flaky_array') AND timestamp >= '$start'"
  [ "$table" = logs ] && where="$where AND source <> 'server'"
  rows=$(sql "SELECT count(*) FROM $table WHERE $where")
  dups=$(sql "SELECT count(*) FROM (SELECT 1 FROM $table WHERE $where GROUP BY drone_id, boot_id, seq HAVING count(*) > 1) d")
  [ "$dups" = 0 ] || fail "$dups keys of flaky drones appear more than once in $table"
  say "$table: $rows rows of flaky drones, no key twice"
done
twice=$(sql "SELECT count(*) FROM (SELECT 1 FROM alerts WHERE status IN ('ACTIVE', 'ACKNOWLEDGED') GROUP BY drone_id, rule HAVING count(*) > 1) d")
[ "$twice" = 0 ] || fail "$twice drones have two open alerts for one rule"
# A flaky drone flies nominally: duplicated, late or reordered frames must
# not make it look in breach.
opened=$(sql "SELECT count(*) FROM alerts WHERE drone_id = ANY('$flaky_array') AND opened_at >= '$start'")
[ "$opened" = 0 ] || fail "$opened alerts opened for flaky drones: $(sql "SELECT drone_id, rule, opened_at FROM alerts WHERE drone_id = ANY('$flaky_array') AND opened_at >= '$start' LIMIT 5")"
say "no drone has two open alerts for one rule, and no flaky drone opened one"

after=$(containers)
[ "$after" = "$before" ] || fail "a container restarted:"$'\n'"before: $before"$'\n'"after:  $after"
say "no container restarted"
say "OK"
