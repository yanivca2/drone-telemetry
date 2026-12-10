# Testing

How to run each kind of test, and the helpers to use when writing them. The implementation plan's "Testing strategy" says which task adds which tests.

## Commands

| Command | What it runs | Needs |
| --- | --- | --- |
| `make test` | Every test: Go (with the race detector, including integration tests), C (in a Linux container, with AddressSanitizer and UBSan) and web | Docker running |
| `make test-unit` | The fast loop: Go without integration tests, C built natively, web | Nothing beyond the toolchain |
| `make coverage` | Everything `make test` runs, with coverage; writes `coverage/index.html` and fails below the floor | Docker running |
| `make e2e` | End-to-end drills: starts the stack with `make up`, runs `tests/e2e/smoke.sh`, then the Playwright browser tests | Docker running |
| `make load` | The 1,000-drone load test (E13.4) | Docker running |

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

`make e2e` runs every drill against the stack from Docker Compose. Each task tagged [E2E] in the plan adds its drill to that target.

- `tests/e2e/smoke.sh` runs `make up`, checks `/healthz`, and waits until a WebSocket client receives a log line, all within 30 s. The client is `tests/e2e/wswait`, a small Go program you can also run on its own: `go run ./tests/e2e/wswait -stream telemetry`.

- `tests/e2e/ingest.sh` waits until PostgreSQL holds telemetry from every drone the simulator runs (1,000 by default) and checks that no `(drone_id, boot_id, seq)` appears twice in `telemetry` or `logs`.

- `web/e2e/kernel-restart.drill.spec.ts` kills drn-0001's C generator inside the simulator container (`pkill -KILL`, like a crash). The page must show the agent's WARN line ("kernel source disconnected"), then its "reconnected after …" line with an outage under 5 s, then new kernel lines, all within 5 s of the kill.

Browser drills that break part of the stack are named `*.drill.spec.ts`. Playwright runs them in their own `drills` project, after every other browser test and one at a time, so they never disturb the others.

**Browser tests** use Playwright and live in `web/e2e/*.spec.ts`. They run against the stack from `make up` (the web service on port 3000):

```sh
pnpm --dir web exec playwright install chromium   # once
pnpm --dir web e2e                                # BASE_URL=http://host:port to target another server
```

## Coverage

`make coverage` runs every test with coverage and merges three reports into `coverage/index.html`:

- Go: `go test -coverpkg=./...`, converted to LCOV with `gcov2lcov`.
- C: gcov data from the container build, collected with `lcov`.
- Web: Vitest's V8 provider (`pnpm --dir web coverage` alone writes `web/coverage/index.html`).

It prints one line, `Total line coverage: N% (covered of total lines)`. Excluded from the total: entry-point wiring (`cmd/` and the web's root layout, `web/app/layout.tsx`, whose `next/font` imports only Next's build can load), the shared test helpers (`internal/testutil/`), the end-to-end test tools (`tests/`), the shadcn/ui kit components copied into `web/components/ui/`, and generated code (`layout_gen.go`, `web/lib/types.ts`).

**The floor.** `coverage/floor.txt` holds the lowest total that passes; `make coverage` and CI fail below it. It only ever goes up: when a change raises the total, raise the floor to the new total in the same commit. CI also fails if a commit lowers `floor.txt` compared with `main`. The aim is 100% of hand-written logic; any gaps left at the end are listed here with a reason (E13.6).
