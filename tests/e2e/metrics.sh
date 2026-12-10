#!/usr/bin/env bash
# Metrics drill (E13.1): after a minute of traffic, the server's /metrics
# lists every metric the central server design names, and the traffic shows
# in them: batches and items accepted, batches timed through the shards and
# drones Online. On a server up for less than MIN_UPTIME it waits first.
# Expects the stack to be up (smoke.sh starts it).
set -euo pipefail

server=${SERVER_URL:-http://localhost:8080}
min_uptime=${MIN_UPTIME:-60} # seconds of traffic before the check

say() { echo "metrics: $*"; }
fail() {
  echo "metrics: FAIL: $*" >&2
  exit 1
}

names=(
  ingest_batches_total ingest_items_total ingest_clock_skew_items_total
  shard_inbox_depth shard_process_seconds
  db_write_lag_seconds db_rows_shed_total db_rows_out_of_range_total
  drones alerts_open alert_transitions_total
  commands_total command_late_results_total
  ws_clients ws_skipped_total ws_resyncs_total
  agent_logs_dropped_total
  go_goroutines go_memstats_heap_alloc_bytes process_resident_memory_bytes
)

scrape() { curl -fsS "$server/metrics"; }
# value <series>: the value of one series, as written in the scrape (0 if absent).
# Printed in full: awk's default keeps 6 digits, too few for a Unix time.
value() { awk -v s="$1" '$1 == s { v = $2 } END { printf "%.17g\n", v + 0 }' <<<"$body"; }

body=$(scrape) || fail "no answer from $server/metrics"
started=$(value process_start_time_seconds)
up=$(awk -v s="$started" -v n="$(date +%s)" 'BEGIN { printf "%d", n - s }')
if [ "$up" -lt "$min_uptime" ]; then
  say "server up ${up} s; waiting until ${min_uptime} s"
  sleep $((min_uptime - up))
  body=$(scrape) || fail "no answer from $server/metrics"
fi

missing=()
for name in "${names[@]}"; do
  grep -q "^# TYPE $name " <<<"$body" || missing+=("$name")
done
[ ${#missing[@]} -eq 0 ] || fail "missing: ${missing[*]}"
say "all ${#names[@]} metrics listed"

# positive <series> <what>: the traffic must show in the series.
positive() {
  awk -v v="$(value "$1")" 'BEGIN { exit !(v > 0) }' || fail "$2: $1 is $(value "$1")"
  say "$1 = $(value "$1")"
}
positive 'ingest_batches_total{result="accepted"}' "no batch accepted"
positive 'ingest_items_total{kind="telemetry",result="accepted"}' "no frame accepted"
positive 'ingest_items_total{kind="log",result="accepted"}' "no log accepted"
positive 'shard_process_seconds_count' "no batch timed"
positive 'drones{status="online"}' "no drone Online"
positive 'db_rows_total{result="written",table="telemetry"}' "no telemetry written"
say "OK"
