#!/usr/bin/env bash
# make demo: start the stack from an empty database (so the demo seed loads),
# wait until it is ready, then print where to look and a guided tour of
# copy-paste commands.
set -euo pipefail
cd "$(dirname "$0")/.."

server=${SERVER_URL:-http://localhost:8080}
web=${WEB_URL:-http://localhost:3000}
control=${CONTROL_URL:-http://localhost:9090}

make reset
make up

# make up returns once every service is healthy; the server is ready to
# take data once /readyz says so.
echo "demo: waiting for the server to be ready"
for _ in $(seq 1 60); do
  curl -fsS -o /dev/null "$server/readyz" && break
  sleep 1
done
curl -fsS -o /dev/null "$server/readyz" || { echo "demo: the server is not ready" >&2; exit 1; }

cat <<EOF

The demo is up, with 24 h of seeded history.

  Fleet Dashboard   $web
  Drone Inspector   $web/drones/drn-0007   (a Warning drone, mid-breach)
  Offline drone     $web/drones/drn-9001
  REST API          $server/api/openapi.json
  Simulator         $control/control/drones

A guided tour (paste each command into another terminal and watch the dashboard):

  1. A log storm: drn-0042's kernel logs 250 times faster for 10 s. Open
     $web/drones/drn-0042 and its live log view; DEBUG is shed, every ERROR arrives.

     curl -X POST $control/control/drones/drn-0042/burst

  2. A flaky network: drn-0003 drops, repeats and reorders its sends and goes
     silent now and then; it turns Offline and comes back, nothing is stored twice.

     curl -X POST $control/control/drones/drn-0003/scenario -d '{"scenario": "flaky"}'

  3. Kill and revive: drn-0011 turns Offline about 10 s after the kill, then
     Online again under a new boot (a restart marker shows in its logs).

     curl -X POST $control/control/drones/drn-0011/kill
     curl -X POST $control/control/drones/drn-0011/revive

  4. A command: send drn-0001 home and follow it from Pending to Completed in
     its Inspector ($web/drones/drn-0001); a charging drone answers Failed.

     curl -X POST $server/api/drones/drn-0001/commands \\
       -H 'Content-Type: application/json' -d '{"type": "RETURN_TO_BASE"}'

  5. Anomalies: drn-0005 gets a breach episode every 2-4 min; its alerts open,
     update and resolve by themselves.

     curl -X POST $control/control/drones/drn-0005/scenario -d '{"scenario": "anomalous"}'

make down stops the stack (keeping its data); make demo starts afresh.
EOF

# make light-demo passes the fleet size in the environment, for this run only.
if [[ -n ${DRONE_COUNT:-}${C_KERNEL_DRONES:-} ]]; then
  cat <<EOF

This run took DRONE_COUNT=${DRONE_COUNT:-(default)} and C_KERNEL_DRONES=${C_KERNEL_DRONES:-(default)}
from the environment. A plain make up or make demo goes back to deploy/.env
(and deploy/.env.local); to keep these settings, put them in deploy/.env.local.
EOF
fi
