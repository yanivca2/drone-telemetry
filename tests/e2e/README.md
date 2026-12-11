# End-to-end drills

`make e2e` runs these against the Docker Compose stack, in this order, then
the browser tests in `web/e2e`. Each script expects the stack to be up;
`seed.sh` starts it afresh with `make reset up`, and `smoke.sh` with `make up`. `make e2e-quick` runs the same with a 20 s
outage in the backpressure drill (`QUICK=1`), a 1-minute flaky fleet and a
30 s browser log storm, for local iteration: too short to fill the low ring at
its default size, so DEBUG shedding is reported there but only required by
the full run.

| Drill | What it shows |
| --- | --- |
| `seed.sh` | From an empty database (`make reset up`), within 5 s of the web app being healthy the dashboard API shows the demo seed: 1,010 drones (the simulator's, from its control API, plus the 10 Offline ones), each of `drn-9001` … `drn-9010` Offline, and the Warning drones' 3 Active `motor_overheat` and 3 Acknowledged `low_battery` alerts. With `make e2e-only` it does not reset: it checks the stack that is up, which must have been freshly seeded (`make reset up`) within the last ~15 min. Settings: `LIMIT` (5), `WARNING_AT_START`, `SERVER_URL`, `WEB_URL`, `CONTROL_URL` |
| `smoke.sh` | The stack comes up and a kernel log line reaches a WebSocket client within 30 s |
| `ingest.sh` | Every drone the simulator runs (1,000 by default) has telemetry in PostgreSQL within 120 s, and no telemetry frame or log line is stored twice (one row per `drone_id`, `boot_id`, `seq`). Settings: `DRONES` (default: the control API's drone count), `LIMIT` (120), `CONTROL_URL`, `COMPOSE` |
| `control.sh` | Through the simulator's control API, a killed drone stops sending and a revived one sends again under a new `boot_id`, and the server stores exactly one WARN restart marker (`seq` −1) for the new boot. Settings: `DRONE` (`drn-0005`), `CONTROL_URL`, `SERVER_URL` |
| `presence.sh` | A drone killed through the control API is reported Offline by `GET /api/drones/{id}` within 11 s (`OFFLINE_AFTER` plus one sweep), and Online again once revived. Settings: `DRONE` (`drn-0007`), `OFFLINE_LIMIT` (11), `SERVER_URL`, `CONTROL_URL`. The browser drill `web/e2e/presence.drill.spec.ts` shows the same in the Fleet Dashboard with `drn-0011` |
| `alerts.sh` | A nominal drone switched to anomalous opens exactly one Active alert within 60 s, whose breach count grows; acknowledging it twice answers 200 and Acknowledged; a reboot mid-breach (kill, revive) keeps that same alert, still Acknowledged and updating; switched back to nominal, the alert resolves by itself and the database holds one alert of that drone and rule. Takes about 1.5 min. Settings: `DRONE` (default: the first running nominal drone), `SERVER_URL`, `CONTROL_URL`, `COMPOSE` |
| `commands.sh` | Through the dashboard API: Return to Base to a flying drone reaches Completed and the drone's telemetry then shows RETURNING; Return to Base to a charging drone reaches Failed ("already charging at base") and the drone keeps charging; a command to a killed drone reaches Timed Out, and reviving the drone does not change that. Drones are picked from `GET /control/drones` by `flight_status`, `battery_pct` and `home_m` (meters from home), so it works at any fleet age: the flying drone is over 1 km out (waiting up to `STATE_WAIT`, 300 s, for one); the charging drone is one below 95 %, else one the drill sends home to charge (an idle drone below 90 %, else the flying or returning drone nearest home). Takes one to a few minutes. Settings: `SERVER_URL`, `CONTROL_URL`, `STATE_WAIT` |
| `metrics.sh` | After a minute of traffic (on a server up for less, it waits until `MIN_UPTIME`, 60 s), `/metrics` lists every metric the central server design names, plus the Go runtime's memory and goroutines, and the traffic shows: batches, frames and logs accepted, batches timed through the shards, drones Online and telemetry rows written. Settings: `MIN_UPTIME`, `SERVER_URL` |
| `backpressure.sh` | Under a log storm and a 60 s server outage, a drone sheds DEBUG logs and counts each drop, every ERROR and CRITICAL log of every drone arrives once the server is back, and the simulator's memory stays flat |
| `flaky.sh` | With the fleet mix `nominal=85,anomalous=10,flaky=5` (set through `POST /control/fleet/mix`; the default changes nothing), the fleet runs for `FLAKY_MINUTES` while every flaky drone gets a harmless command every `COMMAND_EVERY` (10 s). Then: no telemetry frame or agent log of a flaky drone is stored twice, though the chaos layer sends batches twice and out of order; no drone has two open alerts for one rule; flaky drones went Offline in their silences and came back Online (if none had by the end, it waits up to `FLIP_WAIT`, 360 s, as a drone's first silence comes 3–6 min after it turns flaky); some of their commands Timed Out and some Completed; and no container restarted. `make e2e` runs 2 minutes, `make e2e-quick` (`QUICK=1`) 1; the full 10 is for the nightly CI that plan task E13.5 adds. On a stack only minutes old, the `FLIP_WAIT` may add up to 6 minutes. Settings: `FLAKY_MINUTES` (10), `COMMAND_EVERY`, `FLIP_WAIT`, `SETTLE` (60 s for the last commands to end), `SERVER_URL`, `CONTROL_URL`, `COMPOSE` |

`wswait/` is the small WebSocket client the smoke drill uses.

## Which checks to run

`make e2e-nightly` runs the same drills at full length (the flaky fleet for
10 minutes) without the browser tests; the nightly CI workflow
(`.github/workflows/nightly.yml`) runs it with a 300-drone fleet.

The full `make e2e` takes about 14 minutes: it rebuilds and restarts the stack
(`make up`), runs every drill above, the 60 s backpressure outage and its
backlog, 2 minutes of the flaky fleet and up to a minute for its last
commands to end, then the whole Playwright suite (with the 30 s database
outage). Run it only:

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
outage to 20 s, the flaky fleet to 1 minute and the browser log storm to 30 s,
as `make e2e-quick` does,
and `COMPOSE` reaches the drills as in `make e2e`. An unknown name fails
before anything runs, listing the known ones.

Pick by what the change touches:

| Change | Run |
| --- | --- |
| Agent shipping, batching or retries; server ingest or the batch writer | `DRILLS="smoke ingest backpressure"` |
| A database migration, partition upkeep or the telemetry rollup | `DRILLS="smoke ingest"` |
| Health (`/readyz`), the database writer's failure handling, or the health banner | `SPECS="home db-outage"` |
| The simulator, its control API or the C generator | `DRILLS="control" SPECS="kernel-restart"` |
| The flaky scenario's chaos layer, or anything a flaky network stresses (dedup, presence, command timeouts) | `DRILLS="flaky" FLAKY_MINUTES=2` |
| Presence, the offline sweep or fleet deltas | `DRILLS="presence" SPECS="presence fleet"` |
| Alert rules, the alert engine or writer, the alert API, the simulator's scenarios | `DRILLS="alerts" SPECS="fleet"` |
| Commands: the command service or API, the agent's poller or outbox, the command panel | `DRILLS="commands" SPECS="home"` |
| The WebSocket broker or the logs stream | `DRILLS="smoke" SPECS="live logstorm"` (`QUICK=1` for a 30 s storm) |
| Metrics (`/metrics`), or a count a metric reads | `DRILLS="metrics"` |
| The REST API | `SPECS="fleet home"`, plus the drill for the feature behind the endpoint |
| The Fleet Dashboard, the KPI cards, the drone table or its filters | `SPECS="fleet"` |
| The app shell, top bar, themes or the ⌘K search | `SPECS="home"` |
| The drone page: header, reading cards, chart, alerts, commands, layout, not-found | `SPECS="inspector"` (plus `DRILLS="commands"` for the Commands card) |
| The live log view | `SPECS="live logstorm kernel-restart"` |
| The demo seed (its generator or writer), the simulator's fast-forward, `make demo` | `make reset up` first (a fresh seed), then `DRILLS="seed"` plus `SPECS="fleet inspector"` |
| A new or changed setting in `deploy/` (`.env`, a Compose `environment:` or build-arg line) | `DRILLS="smoke"` plus the row of the feature that reads the setting |
| How a service builds or starts: Dockerfile steps, Compose services, volumes, health checks, dependencies | the full `make e2e`: every service may have changed |

The full `make e2e` is otherwise for tasks tagged [E2E] and for an epic's
"Epic done when" check. If one drill or spec fails on a timing or memory
margin, rerun just that one with `make e2e-only`; a clean rerun stands for
it.

Browser specs: `smoke` (the end-to-end smoke test CI runs on every push to `main`, with a 200-drone fleet: the fleet counts appear, an Active alert is acknowledged from the alert feed, and Return to Base and Set Reporting Interval from the Inspector reach Completed), `fleet` (counts, list, filters, the docked logs and alert groups, layouts), `home` (shell,
themes, the ⌘K search, accessibility), `live` (log lines and telemetry
arriving), `inspector` (an overheating drone's chart crossing its threshold
with its alert, accessibility, layout, not-found), and the drills `kernel-restart` (kill drn-0001's generator),
`presence` (drn-0011 Offline and back), `logstorm` (memory and frames
under a storm) and `db-outage` (PostgreSQL stopped for 30 s, `DB_OUTAGE_MS`:
the "Live data may be delayed" banner and a degraded `/readyz` while live
state carries on in memory, then recovery with no manual step and no server
restart). Regular specs run first, then the drill specs one at a time.

## Backpressure drill

The drill stops the server for 60 s and, during that outage, storms one
drone's C kernel generator through `POST /control/drones/{id}/burst`, renewing
the storm every 10 s. Then it starts the server again and waits for the
backlog.

**Why the storm is renewed.** One burst lasts 10 s at 250 times the normal
1 event/s: about 2,500 records. In the generators' usual level mix over 99%
are DEBUG, INFO or WARN, so one burst puts about 2,500 entries in the
low-priority ring, far from the 8,000 (80% of its 10,000 entries) at which it
starts refusing DEBUG. Renewing the burst for the whole outage (about 15,000
records) fills the ring at its default size, so the drill shows shedding as
the agent is really configured, with no test-only settings.

**What "every ERROR arrives" means here.** The agent counts each level's logs
as logged, sent (the server answered 2xx) and dropped, and the control API
reports these with what is buffered and in flight, all read at one moment.
After the backlog drains (every drone but the flaky ones below 100 buffered
items at once: a flaky drone holds about that many through each of its
silences), the drill waits (up to 30 s, 120 s for a flaky drone) until each
drone's high-priority ring and in-flight batch are empty, and requires that in
that snapshot every ERROR and CRITICAL logged was sent and none was dropped.

Settings: `DRONE` (default `drn-0003`), `QUICK`, `OUTAGE_SECONDS` (60, or 20 with `QUICK=1`), `DRAIN_SECONDS`
(90), `SETTLE_SECONDS` (30), `FLAKY_SETTLE_SECONDS` (120: a flaky drone can be silent for 40 s, then back off 30 s), `MEM_GROWTH_MAX_MB` (64 plus 0.1 per drone: 164 for 1,000 drones), `CONTROL_URL`,
`SERVER_ADDR` and `COMPOSE`, the stack's compose command, which `make e2e`
passes.

## Log storm in the browser

`web/e2e/logstorm.drill.spec.ts` opens the Fleet Dashboard, whose live log
view tails the whole fleet, and storms 20 drones (drn-0101 to drn-0120, which
no other drill uses) through `POST /control/drones/{id}/burst` every 10 s (a
refused burst fails the drill). At the view's default of WARN and up, the
fleet alone sends about 100 lines a second, half the fleet-wide stream's cap
of `WS_LOG_RATE` (200); the storm adds about 500, so the view skips
continuously: instead of "lines skipped"
dividers it shows one line, "Live rate ~N lines/s, showing 200/s", and the
drill requires it at every check during the storm.

The drill warms up for 30 s, storming, which fills the 5,000-line ring. Then it leaves
for the not-found page in-app, through the top bar's ⌘K search, and takes a
baseline there. It comes back, storms for `STORM_SECONDS` (300 by default,
120 in `make e2e`, 30 in `make e2e-quick`), and takes `QUIET_SAMPLES`
samples a minute apart (10 by default, 3 in `make e2e` and `make e2e-only`).
Each sample is taken after a forced garbage collection, through the Chrome
DevTools Protocol, and records the JavaScript heap, event listeners and DOM
nodes. Finally the drill leaves again and checks that:

- memory levels off after the storm. The plateau is the mean of the first
  two samples. The last heap sample is at most 3 MB above it, and the last
  listener and DOM-node counts at most 25% above theirs. With more than three
  samples, the least-squares trend must also stay under 250 KB a minute for
  the heap, 15 listeners and 150 DOM nodes;
- leaving the view leaves nothing behind. Against the baseline, listeners
  outside the hidden dashboard are exactly the same; the hidden dashboard's
  own listeners are within 20% and the page's DOM nodes within 10%; the heap
  is within 3 MB; the same subscriptions are open; and no log line arrives;
- frames keep up (the design's frame budget). No main-thread task takes 50 ms
  or more (a long task), and 95% of frames come within 25 ms of the one
  before. At 60 Hz a frame comes every 16.7 ms; the slack is for busy CI
  machines;
- the list never holds more than 60 rows in the DOM, and Pause shows within
  a second at the end, with its "N new lines" counter counting within two.

**Why the baseline includes the hidden dashboard.** With `cacheComponents`,
Next.js keeps a route the user leaves mounted but hidden (React Activity,
`display: none`). Its DOM and its listeners stay, while its effects and
subscriptions are cleaned up. So the not-found page always holds the
dashboard, with a full ring, and the baseline is taken there after the
warm-up, not on a fresh page. A reload would wipe any leak, so the drill
moves in-app. A leaked handler sits on `window`, `document`, the shell or a
socket, outside the hidden dashboard, which is why those counts must match
exactly. The hidden dashboard's own counts depend on what it showed when it
was hidden: which rows, how many of them (25 to 35), and whether the rate
line or a divider showed. Its listeners have moved by up to 10.3%
(165 → 148) between two leaves, so they get 20%. The whole page's DOM nodes
have moved by less than 4%, so they get 10%.

**Why bounds and trends, not a fixed percentage.** The post-GC heap moves by
about 1 MB from minute to minute, and listeners and DOM nodes by about 10%.
With 10 samples, this noise alone gives a trend an uncertainty of about
45 KB, 3.5 listeners and 40 DOM nodes a minute. So the trend limits sit 3 to
4 times above it. A real leak, such as one listener kept per arriving line,
would add thousands a minute.

The page records frame times in a fixed-size histogram, so the probe does not
grow the heap it helps measure. It also keeps the longest animation frame
of 50 ms or more, with the scripts that ran in it (Chrome's Long Animation
Frames API), as `longestFrame` in the drill's numbers. A long task has shown
in two runs out of about ten (68 and 118 ms), never in a Chrome trace, where
the view's own tasks stay under 7 ms; if one fails the drill, `longestFrame`
says what ran.

Measured on 2026-12-10 (macOS, OrbStack, headless Chromium, 1,000 drones,
`STORM_SECONDS=300 QUIET_SAMPLES=10`):

| Measure | Result |
| --- | --- |
| Heap after the storm, MB, one a minute | 14.65, 15.17, 15.23, 14.85, 14.72, 15.40, 14.81, 15.21, 15.13, 15.19 (+0.28 MB over the plateau; trend +31 KB/min) |
| Event listeners | 546, 591, 601, 541, 546, 637, 556, 602, 583, 533 (trend −0.2/min) |
| DOM nodes | 10,652, 11,042, 11,720, 10,391, 10,445, 10,631, 10,817, 10,193, 10,139, 10,826 (trend −66/min) |
| Not-found page, before → after | heap 12.41 → 14.84 MB; listeners outside 341 → 341, hidden dashboard 156 → 169; DOM nodes 10,075 → 10,459; no subscriptions, no log lines |
| Frames | 18,002, all within 17 ms; longest gap 16.8 ms; no long task |
| Rows in the DOM | at most 35 |
| Rate line | shown at 30 of 30 checks; no dividers |
| Pause shown in | 74 ms |

An earlier run, with tighter limits, measured a heap trend of +102 KB/min and
a listener trend of +5.4/min. It also saw the hidden dashboard's listeners
fall 7% (161 → 149), with no growth. That is the noise the limits allow for.
