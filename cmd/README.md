# Entry points

The two Go programs. Each `main.go` reads its settings from the environment, wires the packages together and handles shutdown; the logic lives in the packages, each documented in its own README.

| Program | Entry point | Documented in |
| --- | --- | --- |
| Central server | [server/main.go](server/main.go) | [../internal/README.md](../internal/README.md): settings, packages and tests, including the server tests in [server/](server/) |
| Drone simulator | [simulator/main.go](simulator/main.go) | [../simulator/README.md](../simulator/README.md): settings and tests, including [simulator/main_test.go](simulator/main_test.go) |

```sh
go run ./cmd/server       # needs PostgreSQL (DATABASE_URL) and ALERT_RULES_FILE
go run ./cmd/simulator    # needs a server (SERVER_URL) and mockgen (MOCKGEN_PATH)
```

Both are built into their Docker images by [../deploy/docker](../deploy/docker/). `cmd/` is wiring and is left out of the coverage total; the integration tests next to each `main.go` run it in-process and as a real process.

## Implementation notes

The wiring follows the design docs' module layouts; where it departs, the departure is noted with the package it concerns. The server's start-up, seed, health and shutdown notes are under [../internal/README.md](../internal/README.md#implementation-notes) ("The seed and restarts", "A failed start shares no deadline"); the simulator's flags and settings under [../simulator/README.md](../simulator/README.md#implementation-notes).
