# Testing

How to run each kind of test, and the helpers to use when writing them. The implementation plan's "Testing strategy" says which task adds which tests.

## Commands

| Command | What it runs | Needs |
| --- | --- | --- |
| `make test` | Every test: Go (with the race detector, including integration tests), C (in a Linux container, with AddressSanitizer and UBSan) and web | Docker running |
| `make test-unit` | The fast loop: Go without integration tests, C built natively, web | Nothing beyond the toolchain |
| `make coverage` | Everything `make test` runs, with coverage; writes `coverage/index.html` and fails below the floor | Docker running |
| `make check` | `make lint` and `make coverage` side by side: what to run before every commit | Docker running |
| `make e2e` | Every end-to-end drill against a fresh stack (`make reset up`), then every Playwright browser test; about 14 minutes | Docker running |
| `make e2e-quick` | The same with shorter outages, flaky fleet and log storm, for iterating | Docker running |
| `make e2e-only DRILLS="..." SPECS="..."` | Only the named drills and specs, against the stack that is up (`tests/e2e/README.md` says which to pick for a change) | The stack up |
| `make e2e-nightly` | Every drill at full length (a 10-minute flaky fleet), no browser tests | Docker running |
| `make load` | The 1,000-drone load test: latency, memory and goroutines into `tests/load/RESULTS.md` | Docker running; 10 minutes on a stack up 35 minutes, else up to 45 |
| `make fuzz` | The kernel record decoder's fuzz target for `FUZZTIME` (30 s) | Nothing beyond Go |

CI runs `make lint`, `make coverage` and `make images` on every push, and uploads the coverage report as the `coverage-report` artifact. A nightly workflow runs `make e2e-nightly`: every drill at full length (a 10-minute flaky fleet), with a 300-drone fleet, without the browser tests.

## Go

**Unit tests** sit next to the code (`foo_test.go`) and run with `go test -race`. Prefer table-driven tests.

**Integration tests** use a real PostgreSQL 16 through Testcontainers. A file with integration tests starts with `//go:build integration`, so `make test` runs it and `make test-unit` skips it. Each package gets one container and each test its own empty database:

```go
//go:build integration

func TestMain(m *testing.M) { os.Exit(pgtest.Run(m)) }

func TestWriter(t *testing.T) {
	pool := pgtest.NewPool(t) // fresh database (pool of up to 4 connections), dropped when the test ends
	// ...
}
```

To run them without make, Testcontainers needs to find Docker. With OrbStack or Colima, point it at the active Docker context first (the Makefile does this for you):

```sh
export DOCKER_HOST=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
go test -race -tags integration ./...
```

**Property tests** use [`pgregory.net/rapid`](https://pkg.go.dev/pgregory.net/rapid): `rapid.Check(t, func(t *rapid.T) { ... })`. A failing case is shrunk to a small example and saved under `testdata/rapid/`; plain reruns draw new random cases, so replay it with the `-rapid.failfile=...` flag that the failure message prints. Property tests run 100 cases by default; the shard package's `TestMain` raises that to 1,000 for the shuffle test (shuffled, duplicated and rebooted delivery must leave the same drone state and stored rows as in-order delivery), and `-rapid.checks=N` overrides either. **Fuzz tests** use Go's built-in fuzzing (`func FuzzX(f *testing.F)`); CI fuzzes for 30 s once fuzz targets exist.

**Helpers** in `internal/testutil`:

| Helper | Use it for |
| --- | --- |
| `clock.Clock` (`internal/clock`) and `testutil.NewFakeClock` | Code that waits or measures time takes a `clock.Clock`; production passes `clock.Real()`, tests pass a fake and call `Advance`. `WaitForWaiters` waits until the code under test has started a timer. Advance one deadline at a time and let the code react before the next step: one `Advance` across several ticker periods may deliver fewer ticks, as a slow reader of a real ticker would. |
| `testutil.Golden(t, name, got)` | Comparing output with `testdata/<name>.golden`; run `go test ./pkg -update` to accept new output. |
| `testutil.Eventually` | Waiting for a condition set by another goroutine. |
| `testutil.SyncBuffer` | Capturing logs written by a goroutine under test. |
| `testutil.RunAsHelperProcess`, `RunUntilSIGTERM` | Running a command's `main` as a real process and stopping it with `SIGTERM`. |
| `pgtest` | Integration tests against PostgreSQL (above). |
| `kerneltest` | The real C generator: `BuildMockgen` compiles `kernel/*.c`, `Start` runs it on a test socket and decodes its records, `Send` writes to its control channel. |
| `wstest.Dial` | A WebSocket client for the server's live streams: `WriteJSON`, `ReadJSON`, `ExpectNoMessage` (also fails if the connection drops), `ExpectClose`. It always reads, so it always answers pings; testing the missed-pong rule needs a raw connection that stops reading. |

## C

The tests for the kernel header and the mock generator live in `kernel/tests`. Each file includes `test.h` and defines tests with `TEST(name) { CHECK(...); CHECK_EQ_INT(...); CHECK_EQ_STR(...); }`; the runner finds them automatically. A failed check prints its file and line and fails the run.

- `make test` builds and runs them in a Linux container (`kernel/tests/Dockerfile`: Debian, gcc, lcov) with AddressSanitizer and UBSan, exactly as CI does.
- `make test-unit` builds them natively. On macOS this uses UBSan only, because Apple clang's AddressSanitizer hangs at start-up on macOS 27; memory errors are caught by `make test` and CI. Once Apple fixes it, `make test-c-unit SANITIZE_ASAN=1` turns AddressSanitizer back on locally.
- **Golden records.** `kernel/testdata/records.bin` holds 200 records from the real generator (seed 42) followed by a few hand-built edge records (unknown levels, set padding bytes, a message with no NUL or with bytes after it, invalid UTF-8, extreme codes, sub-millisecond times), and `records.json` the values the C side put into them, including `timestamp_ns` for an exact time check. The agent's decoder must turn each record back into its JSON line (`agent/record_test.go`). `tests/kernel` regenerates both files and fails if the committed ones are stale; after changing the generator, run `make -C kernel golden` and commit the result. The output is the same on every platform we build on (checked on macOS arm64 and Linux arm64 and x86_64; the kernel builds with `-ffp-contract=off` so no compiler fuses floating-point operations differently).
- **Layout.** `agent/kernelabi/cheader` reads `struct kernel_log` from the header with cgo (through a symlink, so Go's build cache notices header edits). Its tests check that the generated `layout_gen.go` matches the header and is current. `tests/kernel` copies the repository, swaps in a header with a different layout, regenerates and runs the agent's tests: that proves a new header needs no Go changes. Tests that build records must therefore use the `kernelabi` constants, never fixed offsets or sizes.
- **Fuzzing.** `FuzzDecoder` (`agent/record_fuzz_test.go`) feeds arbitrary byte streams to the decoder, seeded with each golden record and some cut-off streams. Besides never panicking, the decoder must agree with an independent reading of the same bytes (written in the test, not reusing the decoder's helpers): every whole record gives one event; timestamp, `error_code` (sign-extended by arithmetic), `flow_id` and message (what `strings.ToValidUTF8` makes of the bytes before the first NUL) are as the bytes say; each enum value maps to its level and anything else to UNKNOWN, counted; zeroing the padding changes nothing; reading one byte at a time changes nothing; and the stream ends with `io.EOF` or `ErrPartialRecord` as its length says. `make fuzz` runs it for 30 s, as CI does on every push (`FUZZTIME=5m make fuzz` for longer). A failing input lands in `agent/testdata/fuzz/FuzzDecoder/` (CI uploads it as the `fuzz-failures` artifact): fix the bug and commit the file, so every `go test` replays it.
- **Decoder cost.** `go test -run '^$' -bench Decoder ./agent` decodes the golden records in a loop and reports 0 allocs/op; `TestDecoderDoesNotAllocate` enforces that. Tests named `*DoesNotAllocate` are built only without the race detector (which makes `sync.Pool` drop items on purpose), so `make test`, `make test-unit` and `make coverage` run them in a separate pass, `make test-go-alloc`.
- The generator's process behaviour (control channel, rate, exit codes, seeding) is tested from Go in `tests/kernel`, which runs the built binary with `kerneltest`.
- `make -C kernel test` runs them directly; pass a name fragment to run only matching tests: `./kernel/build/$(uname -s)/test-runner header`.

## Web

**Component tests** use Vitest with Testing Library and jsdom; files are named `*.test.ts(x)` and sit next to the code. Run `pnpm --dir web test`, or `pnpm --dir web test:watch` while working.

| Helper | Use it for |
| --- | --- |
| MSW (`web/test/msw`) | REST mocks. Shared handlers go in `handlers.ts`; a test overrides one with `server.use(http.get(...))`. A request without a handler never reaches the network (MSW answers it with a 500), and the test fails when it ends, even if the code swallowed the error. A test that makes one on purpose removes it with `takeUnhandled()`. |
| `installFakeLiveServer(url)` (`web/test/fakeLiveServer.ts`) | A fake of the server's WebSocket endpoint (mock-socket) for testing `LiveSocket`: it records what the client sends, and `send` and `disconnectAll` push events and drops. It is removed automatically when the test ends; `restore()` removes it earlier, to simulate the server going away. |
| `axe` from `vitest-axe` | Accessibility: `expect(await axe(container)).toHaveNoViolations()`. |

## End-to-end drills

`make e2e` runs every drill against the stack from Docker Compose. Each task tagged [E2E] in the plan adds its drill to that target. `tests/e2e/README.md` gives each drill's exact checks and settings; in short, what each proves:

| Drill | Proves |
| --- | --- |
| `seed.sh` | From an empty database the demo seed is there within 5 s of the web app being healthy: every drone, the 10 Offline ones, the Warning drones' alerts |
| `smoke.sh` | The stack starts and a kernel log line reaches a WebSocket client within 30 s (`tests/e2e/wswait`, also usable alone: `go run ./tests/e2e/wswait -stream telemetry`) |
| `ingest.sh` | Every drone's telemetry is stored, and no frame or log line is stored twice |
| `control.sh` | A killed and revived drone comes back under a new boot, with exactly one restart marker |
| `presence.sh` | A silent drone is Offline within `OFFLINE_AFTER` plus one sweep, and Online again once it reports |
| `alerts.sh` | One alert per breach, acknowledgement is idempotent, a reboot mid-breach keeps the alert, and it resolves by itself |
| `commands.sh` | Return to Base reaches Completed (and the drone returns), Failed (when charging) and Timed Out (to a dead drone, for good) |
| `metrics.sh` | `/metrics` lists every metric the design names, and real traffic shows in them |
| `backpressure.sh` | Under a log storm and a 60 s server outage, DEBUG is shed and counted, every ERROR and CRITICAL arrives, and the simulator's memory stays flat |
| `flaky.sh` | Under drops, duplicates, reordering and silences: nothing stored twice, no duplicate alerts, Offline and back, some commands Timed Out and some Completed |

Browser tests (`web/e2e`): `smoke` (the counts appear, an alert is acknowledged, Return to Base and Set Reporting Interval complete; CI runs it on every push to `main`), `fleet`, `home`, `live`, `inspector` and `visual` (screenshots and accessibility at three widths); and the drills `kernel-restart` (a crashed C generator is reported and reconnects within 5 s), `presence`, `logstorm` (the log view stays bounded and the page's memory returns to its baseline after a storm) and `db-outage` (the "Live data may be delayed" banner and a degraded `/readyz` while PostgreSQL is down, then recovery with no manual step).

Browser drills that break part of the stack are named `*.drill.spec.ts`. Playwright runs them in their own `drills` project, after every other browser test and one at a time, so they never disturb the others.

**Browser tests** use Playwright and live in `web/e2e/*.spec.ts`. They run against the stack from `make up` (the web service on port 3000):

```sh
pnpm --dir web exec playwright install chromium   # once
pnpm --dir web e2e                                # BASE_URL=http://host:port to target another server
```

## Load test

`make load` (`tests/load`) checks the high-level design's targets with the default 1,000-drone fleet. A WebSocket client subscribes to the telemetry of 60 drones spread over the fleet (flaky drones left out: their network delays batches on purpose) and times each live frame from its timestamp to its arrival, while the server's `/metrics` is read every 10 s. It passes when the p95 latency is under 2 s and the least-squares line through the server's heap, resident memory and goroutines rises by at most 10%, 10% and 5% of their means over the 10 minutes; a leak shows as steady growth, GC sawtooth averages out. It measures only once the server has been up 35 minutes: each drone's dedup memory (`DEDUP_KEYS` keys per stream, one a second) fills for about 34 minutes and then holds steady, which a younger server would show as growth. The report, with the drop and duplicate counts over the run, goes to `tests/load/RESULTS.md`; commit it when the code it measured changes.

## Coverage

`make coverage` runs every test with coverage and merges three reports into `coverage/index.html`:

- Go: `go test -coverpkg=./...`, converted to LCOV with `gcov2lcov`.
- C: gcov data from the container build, collected with `lcov`.
- Web: Vitest's V8 provider (`pnpm --dir web coverage` alone writes `web/coverage/index.html`).

It prints one line, `Total line coverage: N% (covered of total lines)`. Excluded from the total: entry-point wiring (`cmd/` and the web's root layout, `web/app/layout.tsx`, whose `next/font` imports only Next's build can load), the shared test helpers (`internal/testutil/`), the end-to-end test tools (`tests/`), the shadcn/ui kit components copied into `web/components/ui/`, and generated code (`layout_gen.go`, `web/lib/types.ts`).

**The floor.** `coverage/floor.txt` holds the lowest total that passes; `make coverage` and CI fail below it. It only ever goes up: when a change raises the total, raise the floor to the new total in the same commit. CI also fails if a commit lowers `floor.txt` compared with `main`. The aim is 100% of hand-written logic.

**Where it stands.** Every line of hand-written logic is covered (100.0%, and the floor is 100.0): Go, C and web, the core packages included (agent rings and shipper, shard classification, the alert and command state machines, the stream broker, the seed generator, `logBuffer` and `LiveSocket`). What that leaves out, and why:

- **The exclusions above** are tested, just not counted: `cmd/` by the integration tests that run the server and simulator in-process and as real processes, the test tools in `tests/` by their own unit tests and by the drills that use them, and generated code by the checks that it is current.
- **Line coverage, not branch coverage.** Go's tool counts statements, so a condition joined with `&&` or `||` can be covered with one side never deciding it. The table tests aim at each side of such conditions; nothing measures it.
- **Timing and resource behaviour** (latency, memory, a stalled worker under real load) is shown by the drills and `make load`, which do not count towards coverage.
- **Browser tests in CI.** The push pipeline runs only the Playwright smoke test; the other browser tests, and the drills that need several minutes or break the stack, run locally with `make e2e`. The screenshot baselines (`web/e2e/visual.spec.ts-snapshots`) are macOS-only: fonts render differently on Linux.
- **The nightly drills** run with 300 drones, as a hosted runner cannot carry 1,000; the full fleet is exercised locally by `make e2e` and `make load`.
