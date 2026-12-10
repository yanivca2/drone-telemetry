# End-to-end drills

`make e2e` runs these against the Docker Compose stack, in this order, then
the browser tests in `web/e2e`. Each script expects the stack to be up;
`smoke.sh` starts it with `make up`. `make e2e-quick` runs the same with a 20 s
outage in the backpressure drill (`QUICK=1`) and a 30 s browser log storm, for
local iteration: too short to fill the low ring at its default size, so DEBUG
shedding is reported there but only required by the full run.

| Drill | What it shows |
| --- | --- |
| `smoke.sh` | The stack comes up and a kernel log line reaches a WebSocket client within 30 s |
| `ingest.sh` | Every drone the simulator runs (1,000 by default) has telemetry in PostgreSQL within 120 s, and no telemetry frame or log line is stored twice (one row per `drone_id`, `boot_id`, `seq`). Settings: `DRONES` (default: the control API's drone count), `LIMIT` (120), `CONTROL_URL`, `COMPOSE` |
| `control.sh` | Through the simulator's control API, a killed drone stops sending and a revived one sends again under a new `boot_id` |
| `presence.sh` | A drone killed through the control API is reported Offline by `GET /api/drones/{id}` within 11 s (`OFFLINE_AFTER` plus one sweep), and Online again once revived. Settings: `DRONE` (`drn-0007`), `OFFLINE_LIMIT` (11), `SERVER_URL`, `CONTROL_URL`. The browser drill `web/e2e/presence.drill.spec.ts` shows the same in the Fleet Dashboard with `drn-0011` |
| `alerts.sh` | A nominal drone switched to anomalous opens exactly one Active alert within 60 s, whose breach count grows; acknowledging it twice answers 200 and Acknowledged; a reboot mid-breach (kill, revive) keeps that same alert, still Acknowledged and updating; switched back to nominal, the alert resolves by itself and the database holds one alert of that drone and rule. Takes about 1.5 min. Settings: `DRONE` (default: the first running nominal drone), `SERVER_URL`, `CONTROL_URL`, `COMPOSE` |
| `commands.sh` | Through the dashboard API: Return to Base to a flying drone reaches Completed and the drone's telemetry then shows RETURNING; Return to Base to a charging drone reaches Failed ("already charging at base") and the drone keeps charging; a command to a killed drone reaches Timed Out, and reviving the drone does not change that. Drones are picked from `GET /control/drones` by `flight_status`, `battery_pct` and `home_m` (meters from home), so it works at any fleet age: the flying drone is over 1 km out (waiting up to `STATE_WAIT`, 300 s, for one); the charging drone is one below 95 %, else one the drill sends home to charge (an idle drone below 90 %, else the flying or returning drone nearest home). Takes one to a few minutes. Settings: `SERVER_URL`, `CONTROL_URL`, `STATE_WAIT` |
| `backpressure.sh` | Under a log storm and a 60 s server outage, a drone sheds DEBUG logs and counts each drop, every ERROR and CRITICAL log of every drone arrives once the server is back, and the simulator's memory stays flat |

`wswait/` is the small WebSocket client the smoke drill uses.

## Which checks to run

The full `make e2e` takes about 6 minutes: it rebuilds and restarts the stack
(`make up`), runs every drill above, the 60 s backpressure outage and its
backlog, then the whole Playwright suite. Run it only:

- before committing a task tagged [E2E] (use `make e2e-quick` while iterating
  on one);
- for an epic's "Epic done when" check.

For any other change that affects the running stack, rebuild with `make up`,
then run just the drills and browser specs the change can affect:

```sh
make up
make e2e-only DRILLS="presence control" SPECS="fleet home"
```

`DRILLS` names `tests/e2e/<name>.sh` scripts, run in the order given; `SPECS`
names `web/e2e/<name>.spec.ts` or `web/e2e/<name>.drill.spec.ts` files.
Without `DRILLS` no drill runs, and without `SPECS` no browser test runs. It
does not rebuild or restart the stack (with it, `smoke.sh` checks the stack
that is up instead of starting it). `QUICK=1` shortens the backpressure
outage to 20 s and the browser log storm to 30 s, as `make e2e-quick` does,
and `COMPOSE` reaches the drills as in `make e2e`. An unknown name fails
before anything runs, listing the known ones.

Pick by what the change touches:

| Change | Run |
| --- | --- |
| Agent shipping, batching or retries; server ingest or the batch writer | `DRILLS="smoke ingest backpressure"` |
| A database migration, partition upkeep or the telemetry rollup | `DRILLS="smoke ingest"` |
| The simulator, its control API or the C generator | `DRILLS="control" SPECS="kernel-restart"` |
| Presence, the offline sweep or fleet deltas | `DRILLS="presence" SPECS="presence fleet"` |
| Alert rules, the alert engine or writer, the alert API, the simulator's scenarios | `DRILLS="alerts" SPECS="fleet"` |
| Commands: the command service or API, the agent's poller or outbox, the command panel | `DRILLS="commands" SPECS="home"` |
| The WebSocket broker or the logs stream | `DRILLS="smoke" SPECS="live logstorm"` (`QUICK=1` for a 30 s storm) |
| The REST API | `SPECS="fleet home"`, plus the drill for the feature behind the endpoint |
| The Fleet Dashboard, the drone list or filters | `SPECS="fleet"` |
| The app shell, top bar, themes or drone search | `SPECS="home"` |
| The Drone Inspector: header, cards, chart, alerts, layout, not-found | `SPECS="inspector"` (plus `DRILLS="commands"` for the command panel) |
| The live log view | `SPECS="live logstorm kernel-restart"` |
| A new or changed setting in `deploy/` (`.env`, a Compose `environment:` or build-arg line) | `DRILLS="smoke"` plus the row of the feature that reads the setting |
| How a service builds or starts: Dockerfile steps, Compose services, volumes, health checks, dependencies | the full `make e2e`: every service may have changed |

The full `make e2e` is otherwise for tasks tagged [E2E] and for an epic's
"Epic done when" check. If one drill or spec fails on a timing or memory
margin, rerun just that one with `make e2e-only`; a clean rerun stands for
it.

Browser specs: `fleet` (counts, list, filters, layouts), `home` (shell,
themes, drone search, accessibility), `live` (log lines and telemetry
arriving), `inspector` (an overheating drone's chart crossing its threshold
with its alert, accessibility, layout, not-found), and the drills `kernel-restart` (kill drn-0001's generator),
`presence` (drn-0011 Offline and back) and `logstorm` (memory and frames
under a storm). Regular specs run first, then the drill specs one at a time.

## Backpressure drill

The drill stops the server for 60 s and, during that outage, storms one
drone's C kernel generator through `POST /control/drones/{id}/burst`, renewing
the storm every 10 s. Then it starts the server again and waits for the
backlog.

**Why the storm is renewed.** One burst lasts 10 s at 50 times the normal
5 events/s: about 2,500 records. In the generators' usual level mix about 95%
are DEBUG, INFO or WARN, so one burst puts about 2,400 entries in the
low-priority ring, far from the 8,000 (80% of its 10,000 entries) at which it
starts refusing DEBUG. Renewing the burst for the whole outage (about 15,000
records) fills the ring at its default size, so the drill shows shedding as
the agent is really configured, with no test-only settings.

**What "every ERROR arrives" means here.** The agent counts each level's logs
as logged, sent (the server answered 2xx) and dropped, and the control API
reports these with what is buffered and in flight, all read at one moment.
After the backlog drains, the drill waits (up to 30 s) until each drone's
high-priority ring and in-flight batch are empty, and requires that in that
snapshot every ERROR and CRITICAL logged was sent and none was dropped.

Settings: `DRONE` (default `drn-0003`), `QUICK`, `OUTAGE_SECONDS` (60, or 20 with `QUICK=1`), `DRAIN_SECONDS`
(90), `SETTLE_SECONDS` (30), `MEM_GROWTH_MAX_MB` (64 plus 0.1 per drone: 164 for 1,000 drones), `CONTROL_URL`,
`SERVER_ADDR` and `COMPOSE`, the stack's compose command, which `make e2e`
passes.

## Log storm in the browser

`web/e2e/logstorm.drill.spec.ts` opens the Fleet Dashboard, whose live log
view tails the whole fleet, and storms 20 drones (drn-0101 to drn-0120, which no other drill uses) through
`POST /control/drones/{id}/burst` every 10 s (a refused burst fails the
drill). The fleet already sends more than the fleet-wide stream's cap of
`WS_LOG_RATE` (200) lines a second, so the view takes a steady flood plus a
"lines skipped" divider about once a second. The server may report one gap in
several `skipped` markers; the view merges markers with no line between them
into one divider. After a 30 s warm-up, which fills the 5,000-line ring, the
drill takes the JavaScript heap after a forced garbage collection (Chrome
DevTools Protocol), keeps the storm going for `STORM_SECONDS` (300 by default,
120 in `make e2e`, 30 in `make e2e-quick`), and checks that:

- the heap, again after a forced collection, is within 20% of the baseline;
- frames keep up (the design's frame budget): no main-thread task of 50 ms
  or more (a long task), and 95% of frames come within 25 ms of the one
  before (60 Hz is one frame every 16.7 ms; the slack is for busy CI
  machines);
- the list never holds more than 60 rows in the DOM;
- dividers appear, Pause shows within a second at the end, and its "N new
  lines" counter is counting within two.

The page records frame times in a fixed-size histogram, so the probe does not
grow the heap it helps measure. `Runtime.getHeapUsage` reports the V8
(JavaScript) heap; DOM nodes live in Blink's own heap and are covered by the
row count instead.

Measured on 2026-12-09 (macOS, OrbStack, headless Chromium, 1,000 drones):

| Storm | Heap before → after | Frames within 17 ms | Longest gap | Long tasks | Most rows in the DOM | Dividers per second | Pause shown in |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 30 s | 8.3 → 9.2 MB (+11.1%) | 100% | 16.8 ms | 0 | 35 | 1.03 | 109 ms |
| 120 s | 8.3 → 9.3 MB (+12.3%) | 100% | 16.8 ms | 0 | 35 | 1.24 | 82 ms |
| 300 s | 8.3 → 8.7 MB (+4.7%) | 100% | 16.8 ms | 0 | 35 | 1.87 | 76 ms |

The heap does not grow with the length of the storm: the ring holds at most
5,000 items, and the DOM about 25 visible rows plus overscan.
