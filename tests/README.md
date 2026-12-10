# Whole-system tests

## What it is

The tests that need more than one package: end-to-end drills against the running Docker Compose stack, the 1,000-drone load test, and tests that run the C mock kernel as a real process. Unit, component and integration tests live next to the code they test, in each component's folder. This folder sits outside the pipeline and drives it from the edges: the simulator's control API, the server's REST, WebSocket and `/metrics`, and PostgreSQL.

| Path | What it holds |
| --- | --- |
| [e2e/](e2e/README.md) | Shell drills (`*.sh`, with `curl` and `jq`) for `make e2e`, and [e2e/wswait](e2e/wswait/main.go), a small WebSocket client that waits for one event |
| [load/](load/) | `make load`: a Go program that times frames to a WebSocket client and samples `/metrics`; its report is [load/RESULTS.md](load/RESULTS.md) |
| [kernel/](kernel/) | Go tests that build and run `mockgen`, check the golden files, and change the kernel header |

The browser tests and browser drills are Playwright specs in [../web/e2e](../web/e2e/); they are described in [../web/README.md](../web/README.md#tests).

## Design

- [01-high-level-design.md](../docs/design/01-high-level-design.md), "Testing strategy": what each level of test proves, and the design targets the load test checks.
- Each layer's design doc ends with its own Testing section: [02-edge-layer.md](../docs/design/02-edge-layer.md), [03-central-server.md](../docs/design/03-central-server.md), [04-data-layer.md](../docs/design/04-data-layer.md), [05-web-dashboard.md](../docs/design/05-web-dashboard.md).
- [../docs/TESTING.md](../docs/TESTING.md) explains how to run each kind of test and what each drill proves.

## Build, run and test

```sh
make e2e                                   # start afresh, every drill, then every browser test (about 14 min)
make e2e-quick                             # the same with short outages and storms
make e2e-only DRILLS="presence alerts"     # chosen drills on the stack already up (SPECS= for browser specs)
make e2e-nightly                           # every drill at full length, no browser tests
make load                                  # 1,000 drones for 10 min, once the server is 35 min old
go test ./tests/...                        # the unit tests of wswait and the load tool, and the kernel tests
go run ./tests/e2e/wswait -stream telemetry   # wait for one live frame
```

[e2e/README.md](e2e/README.md) says which drills to run for a given change.

## Configuration

The drills read environment variables, each with a default; [e2e/README.md](e2e/README.md) lists every drill's settings (`SERVER_URL`, `CONTROL_URL`, `WEB_URL`, `DRONE`, `LIMIT`, `FLAKY_MINUTES` and others). The Makefile passes `QUICK`, `DRILLS`, `SPECS` and `COMPOSE`.

The load tool takes flags (`go run ./tests/load -h`):

| Flag | Default | What it sets |
| --- | --- | --- |
| `-duration` | `10m` (`LOAD_DURATION` in `make load`) | How long to measure |
| `-settle` | `35m` | The server's uptime to wait for before measuring, while its dedup memory fills |
| `-warmup` | `1m` | The least time to let the stack settle first |
| `-drones` | `60` | Drones whose telemetry is timed (at most `WS_MAX_SUBSCRIPTIONS`) |
| `-every` | `10s` | How often `/metrics` is read |
| `-p95-max` | `2s` | The latency target |
| `-heap-growth-max` / `-goroutine-growth-max` | `0.10` / `0.05` | The most the fitted line may rise over the run, as a share of the mean |
| `-fleet-min` | `1000` | The fewest drones the run must see running |
| `-ws`, `-metrics`, `-control` | the local stack | Where the server and simulator are |
| `-out` | `tests/load/RESULTS.md` | The report; other sections in it are kept |

`wswait` takes `-url` (`ws://localhost:8080/ws`), `-stream` (`logs`) and `-timeout` (`30s`).

## Tests

| Test | Kind | What it proves |
| --- | --- | --- |
| [e2e/seed.sh](e2e/seed.sh) | e2e | From an empty database, the demo seed is in place within 5 s of the web being healthy: 1,010 drones, the 10 Offline ones, the Warning drones' alerts |
| [e2e/smoke.sh](e2e/smoke.sh) | e2e | The stack starts and a kernel log line reaches a WebSocket client within 30 s |
| [e2e/ingest.sh](e2e/ingest.sh) | e2e | Every drone's telemetry is stored, and no frame or log line is stored twice |
| [e2e/control.sh](e2e/control.sh) | e2e | A killed and revived drone comes back under a new boot, with exactly one restart marker |
| [e2e/presence.sh](e2e/presence.sh) | e2e | A silent drone is Offline within `OFFLINE_AFTER` plus one sweep, and Online once it reports |
| [e2e/alerts.sh](e2e/alerts.sh) | e2e | One alert per breach; acknowledging twice is harmless; a reboot mid-breach keeps the alert; it resolves by itself |
| [e2e/commands.sh](e2e/commands.sh) | e2e | Return to Base reaches Completed, Failed when charging, and Timed Out (for good) to a dead drone |
| [e2e/metrics.sh](e2e/metrics.sh) | e2e | `/metrics` lists every metric the server design names, and real traffic shows in them |
| [e2e/backpressure.sh](e2e/backpressure.sh) | e2e | Under a log storm and a 60 s server outage, DEBUG is shed and counted, every ERROR and CRITICAL arrives, and the simulator's memory stays flat |
| [e2e/flaky.sh](e2e/flaky.sh) | e2e | Under drops, duplicates, reordering and silences: nothing stored twice, no duplicate alerts, Offline and back, some commands Timed Out and some Completed, no container restarted |
| [e2e/wswait/main_test.go](e2e/wswait/main_test.go) | unit | `wswait` retries until the first matching event, and gives up at its deadline |
| [load/main.go](load/main.go) (`make load`) | load | 1,000 drones for 10 minutes: frame-to-client p95 under 2 s, and memory and goroutines flat; results in [load/RESULTS.md](load/RESULTS.md) |
| [load/main_test.go](load/main_test.go) | unit | Percentiles by nearest rank; the fitted line finds growth, not GC sawtooth; metric parsing; drones spread over the fleet; the verdict; other sections of the report are kept |
| [kernel/mockgen_test.go](kernel/mockgen_test.go) | integration | `mockgen` as a real process: its records, each control character, reconnection, socket clean-up, parent death, exit codes; the golden files are current and reproducible |
| [kernel/header_change_test.go](kernel/header_change_test.go) | contract | A different `kernel_log.h` needs only `make golden` and `go generate`, with no Go code change |

**Coverage:** not counted. `make coverage` leaves `tests/` out of the total, because these are test tools; their own unit tests above, and the drills that use them, exercise them.

## Implementation notes

- **Shell drills, not a Go test client.** The high-level design names "a Go test client against the REST API". The drills are bash with `curl` and `jq`, which are short and easy to read for HTTP checks. Go is used where a shell cannot do the job: [e2e/wswait](e2e/wswait/main.go) for WebSockets, and the load tool.
- **Drills never write to the database.** They act only through the simulator's control API and the server's API, as an operator or a drone would. They read PostgreSQL to check what was stored.
- **The load test waits for a 35-minute-old server.** Each drone's dedup memory fills for about 34 minutes and then holds; a younger server would show that as growth. On a fresh stack `make load` takes about 45 minutes in all.
- **"Frame to dashboard" is frame to WebSocket client.** The load tool times each frame from its timestamp to its arrival at a WebSocket client subscribed as the dashboard is; browser rendering is not included. Flaky drones are left out, because their network delays batches on purpose.
- **Short and full lengths.** `make e2e` runs the flaky fleet for 2 minutes with a 60 s outage; the nightly CI runs it for 10 minutes with 300 drones, as a hosted runner cannot carry 1,000. The full fleet runs locally in `make e2e` and `make load`.
