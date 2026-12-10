# Drone simulator (Go)

## What it is

One Go process that runs the whole fleet of virtual drones, 1,000 by default. Each drone has a deterministic flight model, an edge agent ([../agent](../agent/README.md)) and a kernel log source: its own C `mockgen` process ([../kernel](../kernel/README.md)) or an in-process Go emitter that writes the same bytes. Each drone runs a scenario (nominal, anomalous or flaky), and a control API on `:9090` kills, revives, storms or reassigns drones live. It sits at the start of the pipeline, sending to the central server ([../internal](../internal/README.md)). The entry point is [../cmd/simulator](../cmd/simulator/main.go).

| Path | Job |
| --- | --- |
| [fleet.go](fleet.go) | Starts the drones staggered over the first interval, shares one HTTP client, tracks readiness, kill and revive |
| [drone.go](drone.go) | One drone: its agent, its kernel source, and restarting a generator that exits |
| [command.go](command.go) | Builds each generator's command from `KERNEL_GEN_CMD` (`{socket}`, `{rate}`) |
| [sensors.go](sensors.go), [history.go](history.go) | The agent's sensors over the model; fast-forwarding from the seeded history (`GET /v1/seed`) |
| [scenario.go](scenario.go) | `FLEET_MIX`, scenario switches, and the anomalous scenario's breach episodes |
| [chaos.go](chaos.go) | The flaky scenario's chaos layer around the drone's HTTP client |
| [control.go](control.go) | The control API |
| [model/](model/) | The pure flight model: route, battery, motor temperature, signal, status, episodes, Return to Base |
| [kernelgen/](kernelgen/) | The Go emitter, a port of `kernel/gen.c` writing byte-identical records into an in-memory pipe |

## Design

- [02-edge-layer.md](../docs/design/02-edge-layer.md): process model, kernel sources, telemetry generation, scenarios, the control API and configuration.
- [01-high-level-design.md](../docs/design/01-high-level-design.md): where the simulator sits, and the main settings.
- [04-data-layer.md](../docs/design/04-data-layer.md), "Seed data": how the seed and the live fleet share one model.

## Build, run and test

```sh
make up                                   # the simulator with the rest of the stack (see the root README)
go test -race ./simulator/... ./cmd/simulator
go run ./cmd/simulator                    # alone, against a server on SERVER_URL; needs mockgen (MOCKGEN_PATH)
go run ./cmd/simulator --scenario=flaky   # every drone in one scenario, in place of FLEET_MIX
```

The root README's [Work on the Go code](../README.md#work-on-the-go-code) runs it next to a local server, and [The simulator's control API](../README.md#the-simulators-control-api) lists the control calls.

## Configuration

Defaults are from [../cmd/simulator/main.go](../cmd/simulator/main.go). The agent's own settings (rings, batches, retries, commands) are listed in [../agent/README.md](../agent/README.md#configuration).

| Variable | Default | What it sets |
| --- | --- | --- |
| `SERVER_URL` | `http://server:8080` | The central server |
| `DRONE_COUNT` | `1000` | Drones to run |
| `DRONE_ID_OFFSET` | `0` | Drones are `drn-<offset+1>` onwards, so several simulators can run side by side |
| `SIM_SEED` | `42` | Seed for every model, scenario assignment, episode and chaos fault |
| `FLEET_MIX` | `nominal=85,anomalous=10,flaky=5` | Scenario shares in percent |
| `WARNING_AT_START` | `drn-0007,drn-0013,drn-0021` | Drones started mid-breach, matching their seeded open alerts |
| `TELEMETRY_INTERVAL` | `1s` | Default reporting interval |
| `C_KERNEL_DRONES` | `all` | `all`, or how many drones (the first ones) run `mockgen`; the rest use the Go emitter |
| `KERNEL_GEN_CMD` | unset (Compose: `mockgen --rate {rate} {socket}`) | The generator command template; when unset, `MOCKGEN_PATH --rate {rate} {socket}` |
| `MOCKGEN_PATH` | `mockgen` | The generator binary, when `KERNEL_GEN_CMD` is unset |
| `KERNEL_LOG_RATE` | `1/s` | Average kernel events per drone, for both sources |
| `KERNEL_SOCKET_DIR` | `/tmp/kernel` | Where each drone's socket is made |
| `GENERATOR_RESTART_DELAY` | `1s` | Wait before restarting a generator that exited |
| `GENERATOR_STOP_TIMEOUT` | `5s` | Time a generator gets to exit at shutdown |
| `INGEST_TIMEOUT` | `10s` | Timeout of one request to the server |
| `CONTROL_ADDR` | `:9090` | Control API address |
| `READY_FILE` | empty | A file created once every agent has reached its kernel source, removed at shutdown (Compose's health check) |
| `LOG_LEVEL` | `info` | Log level |

## Tests

| Test | Kind | What it proves |
| --- | --- | --- |
| [model/model_test.go](model/model_test.go) | unit, property | Two hours of a nominal drone; invariants (battery, temperature, signal in range); the same seed gives the same trace whatever the step size; Return to Base from flight, idle and an empty battery |
| [model/episode_test.go](model/episode_test.go) | unit | Each episode breaches and then clears its alert rule, with the documented timing; the warning episode holds both breaches |
| [sensors_test.go](sensors_test.go) | unit | The sensors step the model by elapsed time and report every status change and the home base |
| [history_continuity_test.go](history_continuity_test.go), [history_test.go](history_test.go) | unit | Live data continues the seeded history without a jump; Warning drones stay in breach live; fetching `GET /v1/seed` |
| [scenario_test.go](scenario_test.go) | unit | `FLEET_MIX` parsing and exact, seeded assignment; switching scenarios live; episodes burst the C generator or the Go emitter |
| [chaos_test.go](chaos_test.go) | unit, property | The same seed replays the same faults; fault shares; drops, duplicates, holds (a held batch is never lost), command delays and silences; faults per kind do not depend on goroutine interleaving |
| [drone_test.go](drone_test.go) | integration | A drone ships its generator's logs and restarts a generator that exits; retries a missing generator; clears a stale socket; Go-kernel drones need no process; retry jitter is seeded per drone |
| [fleet_test.go](fleet_test.go) | integration | 100 drones send from distinct IDs; numbering from the offset; staggered starts; three idle connections per drone; the first `C_KERNEL_DRONES` run C |
| [control_test.go](control_test.go) | unit | The control API lists, kills and revives (a revived drone gets a new `boot_id`), storms both kernel sources, and refuses what it cannot do |
| [command_test.go](command_test.go) | unit | `KERNEL_GEN_CMD` templates and `KERNEL_LOG_RATE` parsing |
| [kernelgen/gen_test.go](kernelgen/gen_test.go) | contract | Records are byte-identical to the C generator's golden records and decode the same; modes; no allocation |
| [kernelgen/source_test.go](kernelgen/source_test.go) | unit | The emitter streams in real time, continues its sequence when reopened, takes storms at once and skips ahead after a stall instead of bursting |
| [../cmd/simulator/main_test.go](../cmd/simulator/main_test.go) | integration | Configuration and flags; the ready file; the control API served; asking the server for the seeded history; a clean exit on `SIGTERM` |

**Coverage:** 100% of the simulator's lines (1,157 of 1,157), from `make coverage`. `cmd/simulator` is wiring and is not counted; its tests above run it.

## Implementation notes

- **Settings beyond the design's table.** `KERNEL_GEN_CMD`, `MOCKGEN_PATH`, `KERNEL_SOCKET_DIR`, `KERNEL_RECONNECT_MIN` / `KERNEL_RECONNECT_MAX`, `GENERATOR_RESTART_DELAY`, `GENERATOR_STOP_TIMEOUT`, `INGEST_TIMEOUT`, `READY_FILE` and `LOG_LEVEL` are settings too (see [Configuration](#configuration)): the design names the limits they carry (the reconnect backoff, the 10 s request timeout) without naming variables, and the generator command, socket directory and ready file came with running `mockgen` as a child process in Compose.
- **One flag.** The edge design says every setting also has a command-line flag. Only `--scenario` does: Compose passes environment variables, and one configuration route is simpler to document and test.
- **1,000 generator processes are fine.** E5.8 measured the default (every drone on C) at under one core and about 300 MiB for the container ([../tests/load/RESULTS.md](../tests/load/RESULTS.md)), so the edge design's fallback, one C process for the whole fleet, was not built.
- **A held batch is acknowledged by the chaos layer.** The flaky scenario holds 15% of batches back and sends them after the next one. The chaos layer answers the agent `202` itself and keeps the batch until a later batch has been taken, so a held batch is never lost while its drone runs. A flaky drone killed and never revived loses the batch it held.
- **Command delays apply only to answers that carry commands**, and end 100 ms before the agent's own poll deadline, so a delayed command arrives late but is never lost to a timed-out poll.
- **Chaos and episode figures are constants.** The fault percentages, silences, storm and episode factors define the scenarios rather than tune the system, so they are not settings.
- **Fast-forward is capped at 48 hours** past the seed's epoch; a stack restarted later than that starts its drones fresh.
- **Generator stderr** is logged at WARN as it arrives, without a rate limit; mockgen writes there only on a failure.
- **Staggered start.** Drones (and their generators) start spread over the first telemetry interval, so 1,000 of them never connect at once. The container needs `init: true` and 65,536 open files, both set in Compose.
