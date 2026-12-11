# Load results

## 1,000 drones on the C generator (E5.8)

`make up` with the defaults in `deploy/.env`: `DRONE_COUNT=1000`,
`C_KERNEL_DRONES=all` (every drone runs its own `mockgen` process),
`TELEMETRY_INTERVAL=1s` and `KERNEL_LOG_RATE=5/s`. Measured on 2026-12-09.

**Machine:** Apple M5 laptop (10 cores, 16 GB) on macOS 27.0.1. Docker
Engine 29.8.2 runs in OrbStack's VM, which has 10 CPUs and 7.8 GiB of memory.

**Simulator container.** Twelve `docker stats` samples were taken 4 s apart,
once the fleet had settled:

| Measure | Value |
| --- | --- |
| CPU | 66–90% of one core (median about 78%) |
| Memory (cgroup) | 247–297 MiB |
| Processes | 1,002: the simulator, 1,000 `mockgen` generators and `docker-init` |
| PIDs (processes and threads) | 2,017 |

Inside the container:
- The simulator process (agents, models, control API) holds about 263 MiB
  resident and runs about 1,016 OS threads. Most are each blocked in
  `wait4` on one generator, one per drone.
- Each `mockgen` holds about 0.57 MiB resident. Most of that is the shared
  binary and libc, so the 1,000 add far less than their 565 MiB summed RSS.
  The cgroup figure above is the real total.

**Rest of the stack** at the same time:

| Service | CPU | Memory |
| --- | --- | --- |
| server | 23–38% of one core | 33–84 MiB |
| postgres | 21–33% of one core | 84–156 MiB |

**Throughput.** PostgreSQL received about 980 telemetry rows and 2,460 log
rows per second, and holds a `drones` row for each of the 1,000 drones. No
service logged a warning or an error.

**Ingest drill.** `tests/e2e/ingest.sh` found telemetry from all 1,000 drones
and no `(drone_id, boot_id, seq)` key stored twice in `telemetry` or `logs`.

**Conclusion.** 1,000 generator processes fit comfortably on a laptop, so the
[edge layer design's one-process alternative](../../docs/design/02-edge-layer.md#process-model) is not needed. For a lighter run,
set `C_KERNEL_DRONES` to a number in `deploy/.env.local`; the remaining
drones then use the Go emitter.

The full load test with latency and loss figures is E13.4 (`make load`).

<!-- make load: start -->
## Load test: latency, memory and goroutines (E13.4)

Written by `make load` (`tests/load`) on 2026-12-10 18:19 UTC, on darwin/arm64 with 10 CPUs.

**Verdict: PASS**

The simulated fleet of 1000 drones ran for 10m0s, starting once the server had been up 50m0s (its per-drone dedup memory, `DEDUP_KEYS` keys per stream at one a second, fills for about 34 minutes and then holds steady, so memory is measured after that). A WebSocket client subscribed to the telemetry of 60 of them, spread over the fleet (flaky drones left out: their network delays batches on purpose), and timed each frame from its timestamp to its arrival. The server's `/metrics` was read every 10s.

### Frame to dashboard latency

| Frames | p50 | p95 | p99 | Max | Target |
| --- | --- | --- | --- | --- | --- |
| 35990 | 491 ms | 960 ms | 996 ms | 1163 ms | p95 under 2s |

Late frames (stale or history), timed with the rest: 0. Frames received before their own timestamp (clock skew between the containers), counted as 0: 0. Sampled drones that sent no frame: 0. Telemetry the client missed (skipped markers): 0. Resyncs or errors: 0. Each of these but the late frames fails the run (frames from the future only past 0.1%).

### Server memory and goroutines

| Gauge | First | Last | Min | Max | Fitted growth over the run | Limit |
| --- | --- | --- | --- | --- | --- | --- |
| `go_memstats_heap_alloc_bytes` | 357.4 MB | 437.4 MB | 346.2 MB | 663.5 MB | -4.1% | 10% |
| `process_resident_memory_bytes` | 771.0 MB | 770.4 MB | 770.1 MB | 771.6 MB | -0.1% | 10% |
| `go_goroutines` | 2316 | 2174 | 2149 | 2524 | -8.5% | 5% |

The fitted growth is the least-squares line's rise over the run, as a share of the gauge's mean: a leak shows as steady growth, while GC sawtooth averages out.

### Counts over the run

| Series | Change |
| --- | --- |
| `ingest_batches_total{result="accepted"}` | 597383 |
| `ingest_batches_total{result="busy"}` | 0 |
| `ingest_batches_total{result="unavailable"}` | 0 |
| `ingest_items_total{kind="telemetry",result="accepted"}` | 593514 |
| `ingest_items_total{kind="telemetry",result="duplicate"}` | 0 |
| `ingest_items_total{kind="log",result="accepted"}` | 602059 |
| `ingest_items_total{kind="log",result="duplicate"}` | 0 |
| `db_rows_shed_total{table="telemetry"}` | 0 |
| `db_rows_shed_total{table="logs"}` | 0 |
| `agent_logs_dropped_total{level="DEBUG"}` | 0 |
| `agent_logs_dropped_total{level="INFO"}` | 0 |
| `agent_logs_dropped_total{level="ERROR"}` | 0 |
| `agent_logs_dropped_total{level="CRITICAL"}` | 0 |
| `ws_skipped_total{stream="telemetry"}` | 0 |

Rerun with `make load` (`LOAD_DURATION` sets the length).
<!-- make load: end -->
