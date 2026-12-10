# Edge agent (Go)

## What it is

The agent that runs on each drone. It reads `struct kernel_log` records from the kernel's Unix socket ([../kernel](../kernel/README.md)), turns them into JSON logs with the drone's identity and position, and adds a telemetry frame every interval. It keeps everything in bounded priority rings and ships gzipped batches to the central server ([../internal](../internal/README.md)), resending until the server takes them. It also long-polls for commands, runs each one once and reports on it. It is a Go package with no binary of its own: the simulator ([../simulator](../simulator/README.md)) runs one agent per virtual drone.

| File | Job |
| --- | --- |
| [record.go](record.go) | Decodes 128-byte records with `io.ReadFull`, using only the generated layout in [kernelabi/layout_gen.go](kernelabi/layout_gen.go); pooled events, no allocation |
| [enrich.go](enrich.go) | Adds drone ID, location, firmware, `boot_id` and a `seq` per stream |
| [ring.go](ring.go), [buffers.go](buffers.go) | The three rings (high, low, telemetry), the drop rules and drop counts |
| [shipper.go](shipper.go) | Fills batches in priority order, gzips them, posts one at a time, backs off |
| [commands.go](commands.go) | The command long-poll, exactly-once execution, and the report outbox |
| [agent.go](agent.go) | Wiring: the kernel connection loop and the per-drone goroutines |
| [kernelabi/](kernelabi/) | The record layout generated from `kernel_log.h` by `go generate ./agent/kernelabi` (needs cgo; the agent itself does not) |

## Design

- [02-edge-layer.md](../docs/design/02-edge-layer.md): the kernel bridge, the processing pipeline, priority rings, shipping, command handling and their tests.
- [01-high-level-design.md](../docs/design/01-high-level-design.md): the agent–server contract, identity and ordering, and the backpressure chain.

## Build, run and test

The agent runs inside the simulator; see the root README's [Quick start](../README.md#quick-start) for the whole stack and [Work on the Go code](../README.md#work-on-the-go-code) for running the simulator alone.

```sh
go test -race ./agent/...                     # unit, property and contract tests
go test -run=^$ -fuzz=FuzzDecoder ./agent     # fuzz the decoder (make fuzz runs it for 30 s)
go generate ./agent/kernelabi                 # after changing kernel/kernel_log.h; commit layout_gen.go
```

## Configuration

The agent reads no environment variables itself: the simulator reads them and fills `agent.Config`. A zero field takes the default below.

| Variable | Default | `Config` field | What it sets |
| --- | --- | --- | --- |
| `SERVER_URL` | `http://server:8080` | `ServerURL` | The central server |
| `TELEMETRY_INTERVAL` | `1s` | `TelemetryInterval` | One frame per interval; changed per drone by Set Reporting Interval |
| `INGEST_TIMEOUT` | `10s` | `RequestTimeout` | Timeout of each POST |
| `KERNEL_RECONNECT_MIN` / `_MAX` | `100ms` / `5s` | `ReconnectMin`, `ReconnectMax` | Backoff before reconnecting to the kernel socket |
| `RING_HIGH` / `RING_LOW` / `RING_TELEMETRY` | `50000` / `10000` / `600` | `RingHigh`, `RingLow`, `RingTelemetry` | Ring sizes |
| `RING_LOW_DEBUG_PCT` | `80` | `RingLowDebugPct` | The low ring refuses DEBUG above this percentage full |
| `BATCH_MAX_ITEMS` / `BATCH_MAX_BYTES` / `BATCH_MAX_WAIT` | `500` / `256KB` / `1s` | `BatchMaxItems`, `BatchMaxBytes`, `BatchMaxWait` | A batch goes out at whichever comes first |
| `RETRY_BACKOFF_BASE` / `_MAX` | `250ms` / `30s` | `RetryBackoffBase`, `RetryBackoffMax` | Resend backoff, full jitter |
| `COMMAND_POLL_WAIT` | `25s` | `CommandPollWait` | The `wait` each long-poll asks for |
| `COMMAND_DEDUP_IDS` / `COMMAND_DEDUP_TTL` | `1000` / `10m` | `CommandDedupIDs`, `CommandDedupTTL` | Recent command IDs remembered |
| `COMMAND_OUTBOX_SIZE` | `1000` | `CommandOutboxSize` | Unconfirmed command reports kept |

## Tests

| Test | Kind | What it proves |
| --- | --- | --- |
| [record_test.go](record_test.go) | unit, contract | Records written by C decode field by field; golden records decode to the C generator's JSON; invalid UTF-8 and unknown levels; end of stream and partial records; every integer size and sign |
| [record_fuzz_test.go](record_fuzz_test.go) | fuzz | Random bytes never panic the decoder, and unknown levels become `UNKNOWN` |
| [record_alloc_test.go](record_alloc_test.go) | unit | Steady-state decoding allocates nothing |
| [enrich_test.go](enrich_test.go) | unit | Each stream is numbered separately, and items leave in `seq` order under concurrency |
| [buffers_test.go](buffers_test.go) | unit, property | With room left no ERROR or CRITICAL is ever dropped; DEBUG is refused above 80%; every drop is counted; commit after an overwrite keeps newer entries; a concurrent producer and consumer |
| [shipper_test.go](shipper_test.go) | unit, property | Batches fill high, then telemetry, then low, within the item and byte limits; flush at items, bytes or time; drop counts ride along and add up; gzip round trip |
| [retry_test.go](retry_test.go) | unit | Against an `httptest` server: retries resend identical bytes; `Retry-After` is honoured up to the maximum; full jitter; `400` and `413` drop the batch with a CRITICAL agent log; `408`, `429` and `5xx` are retried; items stay buffered while stopping |
| [commands_test.go](commands_test.go) | unit | A command delivered three times runs once; expired commands are refused; reports are retried, ride in batches when direct posts fail, and leave the outbox once either route is confirmed; interval limits |
| [agent_test.go](agent_test.go) | unit, integration | A real Unix socket: records split across writes; reconnect with backoff after a close or a partial record; a restart gets a new `boot_id` and numbers from 0; status changes become agent logs; unknown levels are counted |
| [kernelabi/cheader/cheader_test.go](kernelabi/cheader/cheader_test.go) | contract (cgo) | [kernelabi/layout_gen.go](kernelabi/layout_gen.go) matches `kernel_log.h` and is current; layouts the decoder cannot read are refused |
| [kernelabi/cheader/nocgo_test.go](kernelabi/cheader/nocgo_test.go) | unit | Without cgo the layout check is skipped on a laptop, but fails in CI, so CI always checks the layout |

The decoder's golden files come from [../kernel/testdata](../kernel/testdata); [../tests/kernel/header_change_test.go](../tests/kernel/header_change_test.go) proves a changed header needs no Go change.

**Coverage:** 100% of the agent's lines (946 of 946), from `make coverage`. The generated `layout_gen.go` is not counted.

## Implementation notes

- **Five goroutines per drone, not four.** The kernel reader, telemetry ticker, shipper and command poller are as designed. A fifth, the report loop, posts and retries command reports from the outbox, so a slow report post never holds up the next long-poll.
- **Three connections per drone.** The simulator's shared HTTP client keeps three idle connections per drone (data, the long-poll and report posts), where the design asked for at least two, so no drone waits on the pool.
- **A refused DEBUG uses no `seq`.** `seq` is assigned when an item enters a ring, so a DEBUG refused at the door leaves no gap in the numbering; it is counted as dropped.
- **Firmware is a constant**, `0.1.0` ([agent.go](agent.go)), sent in every batch and log. Nothing in the simulator changes it.
- **Kernel reconnect has no jitter.** The design gives none, and each agent has its own local socket, so redialling in step is harmless.
- **One WARN per kernel outage, not one per attempt.** The design logs a WARN whenever the socket closes. The agent logs it when a connection that delivered records ends, or once the backoff reaches `KERNEL_RECONNECT_MAX` if the kernel never answered; failed dials in between are debug logs. A source that accepts and drops connections would otherwise write a WARN every 100 ms.
- **Drop summaries ride in batches, not in agent logs.** The design lists drop summaries among the agent's logs. Every batch already carries the per-level drop totals in `dropped`, which the server counts and the dashboard shows, so a log would repeat them; the only drop the agent logs is the overwrite of high-priority entries, which is rare and serious.
- **Memory only.** The rings are not spooled to disk; a killed drone loses what it had not sent. The server writes a "drone restarted" marker so the loss is visible (a trade-off in the root README).
- **Return to Base** is carried out by an `Actuator`, the simulator's drone model; it fails when the drone is charging or its battery is below 5%.
