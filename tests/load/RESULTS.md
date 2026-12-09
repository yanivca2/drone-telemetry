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
edge layer doc's one-process alternative is not needed. For a lighter run,
set `C_KERNEL_DRONES` to a number in `deploy/.env.local`; the remaining
drones then use the Go emitter.

The full load test with latency and loss figures is E13.4 (`make load`).
