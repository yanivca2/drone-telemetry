# Mock kernel (C)

## What it is

The C side of each drone. [kernel_log.h](kernel_log.h) defines `struct kernel_log`, the fixed 128-byte log record. `mockgen` stands in for a drone's kernel: it creates a Unix socket and writes those records to the agent that connects. It is the first hop of the pipeline: mockgen → agent ([../agent](../agent/README.md)) → server. The simulator ([../simulator](../simulator/README.md)) starts one mockgen per drone.

## Design

- [02-edge-layer.md](../docs/design/02-edge-layer.md), "Kernel event bridge": the record, decoding, socket failures, and why decoding avoids cgo.
- [01-high-level-design.md](../docs/design/01-high-level-design.md): the kernel → agent contract among the other layer boundaries.

The record layout, byte order, framing, message and level rules, and what a different header or generator would touch are in the root README's [kernel interface](../README.md#the-kernel-interface) section.

## Build, run and test

```sh
make -C kernel             # build kernel/build/<OS>/mockgen
make -C kernel test        # build and run the C tests natively (UBSan; AddressSanitizer too on Linux)
make -C kernel golden      # regenerate testdata/records.bin and records.json
make test                  # from the root: the C tests in a Linux container with AddressSanitizer and UBSan
go test ./tests/kernel     # mockgen as a real process, the golden files, and a changed header
kernel/build/$(uname -s)/mockgen [--rate <events/s>] [--seed <n>] <socket-path>
```

The root README's [Work on the mock kernel](../README.md#work-on-the-mock-kernel) shows how to watch the records and drive the control channel by hand.

## Configuration

mockgen reads no environment variables. The simulator passes its settings as flags through `KERNEL_GEN_CMD` ([../simulator](../simulator/README.md#configuration)).

| Setting | Default | What it sets |
| --- | --- | --- |
| `--rate <events/s>` | `1` (`GEN_DEFAULT_RATE`) | Average events per second, 0.01 to 1,000; the simulator passes `KERNEL_LOG_RATE` |
| `--seed <n>` | from the clock and process ID | Fixes the levels, messages, flows and intervals |
| `--golden <n> --seed <s> <file>` | | Writes n records to a file without a socket, and prints the JSON they must decode to |
| stdin `n` / `e` / `s` / `q` | normal | Mode: normal; a 5 s error episode (ERROR and CRITICAL in one flow, twice the rate); a 10 s log storm (250 times the rate); quit |
| `SANITIZE_ASAN=1` (make) | unset | Forces AddressSanitizer on macOS, where Apple clang's hangs at start-up |
| `CC` (make) | `cc` | C compiler |

The episode and storm factors and durations are fixed constants in [gen.h](gen.h), not settings.

## Tests

| Test | Kind | What it proves |
| --- | --- | --- |
| [tests/test_kernel_log.c](tests/test_kernel_log.c) | unit (C) | The record is 128 bytes with the documented offsets, and the level values are stable |
| [tests/test_gen.c](tests/test_gen.c) | unit (C) | Seeded randomness is reproducible; every level's templates fit the message; the level mix, flows and error codes; the error episode and storm; interval averages per mode; control characters; argument parsing; the JSON for golden files, including invalid UTF-8 handled as Go does |
| [tests/test_framework.c](tests/test_framework.c) | unit (C) | The small test framework's own checks |
| [../tests/kernel/mockgen_test.go](../tests/kernel/mockgen_test.go) | integration | mockgen as a real process: the level mix on the socket, each control character, serving the next agent after a disconnect, socket clean-up and stale-socket replacement, exit when the parent dies, exit status 1 without a socket; the golden files are current and reproducible |
| [../tests/kernel/header_change_test.go](../tests/kernel/header_change_test.go) | contract | A reordered header with other sizes needs only `make golden` and `go generate`: no Go code change |
| [../agent/kernelabi/cheader/cheader_test.go](../agent/kernelabi/cheader/cheader_test.go) | contract | The agent's generated layout matches this header, and fails while it is stale |
| [../agent/record_test.go](../agent/record_test.go) `TestDecoderMatchesGolden` | contract | The agent decodes [testdata/records.bin](testdata/records.bin) to exactly [testdata/records.json](testdata/records.json) |
| [../simulator/kernelgen/gen_test.go](../simulator/kernelgen/gen_test.go) | contract | The Go emitter writes records byte-identical to this generator's golden records |

The C tests run with AddressSanitizer and UBSan in the Linux container (`make test`), and with UBSan natively on macOS.

**Coverage:** 100% of the kernel sources' lines (251 of 251), from `make coverage`. The tests themselves are not counted.

## Implementation notes

- **We wrote the header.** No `kernel_log.h` was provided; the team confirmed on Dec 8 that we define it from the brief's fields. It matches the layout the edge design assumed (`uint64_t` timestamp, `uint8_t` level, `int32_t` error code, `uint32_t` flow ID, `char` message), with a 108-byte message to make the record 128 bytes.
- **Generated layout, not a hand-written cgo test.** The edge design sketched a cgo test that compares hand-written Go offsets with the header. Instead, `go generate ./agent/kernelabi` writes the Go layout from the header, and a cgo test fails while that file is stale. The safety is the same, and a changed header needs no hand edits.
- **The control channel is our own extra.** Single characters on stdin switch modes, so the simulator can start error episodes and log storms. Nothing after the agent's decoder depends on it; a different generator without it still works, but the storm drill and the anomalous scenario's error bursts need it.
- **Records only while connected.** The generator writes only while an agent is connected and waits for the next connection after a disconnect, so nothing is queued for a missing agent, and every connection starts on a record boundary. While serving a socket it never writes an unknown level, so `UNKNOWN` comes only from tests: the golden set written by `--golden` includes two records with levels 5 and 255 on purpose, so the decoder's handling of them is checked against real generator output.
- **Default rate.** The default is one event per second (`KERNEL_LOG_RATE=1/s`), as the edge design's settings table says; its prose estimate of about 5,000 records a second for the fleet assumed five and is stale. One a second keeps the live tail readable and the stored log volume at about a fifth of the data design's estimate, while a storm still shows shedding; the E5.8 resource measurement in [tests/load/RESULTS.md](../tests/load/RESULTS.md) used `5/s` to measure the C path under more load.
- **A stalled agent blocks the writer.** The socket is blocking, so an agent that stops reading holds up its generator, and that generator only. It has not mattered, because the agent's reader never waits on the network. Non-blocking writes that drop on `EAGAIN` would be the fix if chaos ever froze agents.
- **Reproducible floating point.** Builds use `-ffp-contract=off`, so golden records match across compilers and platforms.
