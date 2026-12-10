# Deployment

## What it is

Everything needed to run the system with one command. [docker-compose.yml](docker-compose.yml) defines four services (PostgreSQL 16, the central server, the drone simulator with the C mock kernel, and the web dashboard), with health checks that order the start-up. [.env](.env) holds the shared settings with a comment on each, and [alerts.yaml](alerts.yaml) the alert rules the server loads. [docker/](docker/) holds a multi-stage Dockerfile per image. It wraps every other component: [../kernel](../kernel/README.md) and [../simulator](../simulator/README.md) in the simulator image, [../internal](../internal/README.md) in the server image, and [../web](../web/README.md) in the web image.

| File | Job |
| --- | --- |
| [docker-compose.yml](docker-compose.yml) | The four services, their settings (each with its default after `:-`), ports, health checks, the data volume |
| [.env](.env) | Shared settings; per-machine overrides go in `deploy/.env.local`, which git ignores |
| [alerts.yaml](alerts.yaml) | Alert rules, mounted into the server at `/config/alerts.yaml` |
| [docker/server.Dockerfile](docker/server.Dockerfile) | The server: Go build, then Alpine, non-root |
| [docker/simulator.Dockerfile](docker/simulator.Dockerfile) | `mockgen` built with gcc, the simulator built with Go, both on Alpine, non-root |
| [docker/web.Dockerfile](docker/web.Dockerfile) | The Next.js standalone build on Node 26 Alpine, with the `NEXT_PUBLIC_*` settings as build arguments |

## Design

- [01-high-level-design.md](../docs/design/01-high-level-design.md), "Deployment, configuration and seed data": the services, start-up order and main settings.
- [03-central-server.md](../docs/design/03-central-server.md), "Alert engine" and "Configuration and observability": the rules file, the health checks that drive Compose, and the server's settings.

The root README's [Containers](../README.md#containers) section describes the services, and [Configuration](../README.md#configuration) lists every setting.

## Build, run and test

```sh
make demo        # start afresh with the demo seed, wait until ready, print the URLs and a tour
make up          # build and start; returns once every service is healthy (reads .env, then .env.local)
make images      # build the images only
make logs        # follow the logs
make down        # stop, keeping the data
make reset       # stop and delete the data volume
docker compose -f deploy/docker-compose.yml up --build   # without make; Compose reads deploy/.env by itself
docker compose -f deploy/docker-compose.yml restart server  # after editing alerts.yaml
```

## Configuration

Compose reads these itself, besides passing each service its settings (listed per service in the root README's [Configuration](../README.md#configuration)).

| Variable | Default | What it sets |
| --- | --- | --- |
| `POSTGRES_DB` / `POSTGRES_USER` / `POSTGRES_PASSWORD` | `fleet` / `fleet` / `fleet` | The database and its credentials (local demo values, not a secret) |
| `POSTGRES_PORT` | `5432` | PostgreSQL's port on this machine |
| `DATABASE_URL` | built from the `POSTGRES_*` values | The server's connection string |

**Alert rules.** Each rule in [alerts.yaml](alerts.yaml) has an `id`, a `metric` (`battery_pct`, `motor_temp_c` or `signal_dbm`), a `breach` and a strictly safer `clear` condition (`<`, `<=`, `>` or `>=` and a number), an optional `for` duration the breach must last, and a `severity` (`WARN` or `CRITICAL`). The shipped rules: `low_battery` (below 20, clears at 25 or more, WARN), `motor_overheat` (above 85 °C, clears at 80 or less, CRITICAL) and `weak_signal` (below −100 dBm for 5 s, clears at −95 or more, WARN). An invalid file stops the server with a message naming the rule and the problem.

**Ports.** Published: `3000` (web), `8080` (server), `5432` (PostgreSQL) and `127.0.0.1:9090` (the simulator's control API, from this machine only). Not published: the server's profiler on `6060`.

## Tests

There is no code here, so there is no coverage figure. What checks it:

| Test | Kind | What it proves |
| --- | --- | --- |
| [../internal/alerts/rules_test.go](../internal/alerts/rules_test.go) `TestShippedRules` | unit | The shipped `alerts.yaml` loads and holds exactly the rules above |
| `make images` in [CI](../.github/workflows/ci.yml) | build | Every image builds on every push |
| CI's "Browser smoke test against the stack" job | e2e | On a push to `main`, the stack starts from this Compose file with 200 drones and the smoke test passes |
| [../tests/e2e/seed.sh](../tests/e2e/seed.sh) and the other drills in [../tests/e2e](../tests/e2e/README.md) | e2e | `make e2e` starts this stack afresh: the health checks order the start-up, the seed is in place within 5 s of the web being healthy, and every drill runs against it |
| [../web/e2e/db-outage.drill.spec.ts](../web/e2e/db-outage.drill.spec.ts) | e2e | With PostgreSQL stopped, `/readyz` turns degraded, and the stack recovers by itself once it returns |

## Implementation notes

- **`/readyz` drives the server's health check**, as the design asks: a degraded server (database unreachable, writes failing or lagging, a stalled shard) shows as unhealthy after the check's retries. Nothing restarts it, because live state carries on in memory.
- **`make up`, not only `docker compose up`.** The design's one command is `docker compose up --build`, which still works from `deploy/`. `make up` adds `deploy/.env.local` and `--wait`, so it returns only once every service is healthy.
- **The simulator needs `init: true` and 65,536 open files** for 1,000 generator processes; neither is in the design's service table.
- **`docker kill` is a manual stop.** Services restart `unless-stopped`, so a container stopped with `docker kill` stays down. To simulate a crash, kill the process inside it (for example `docker run --rm --privileged --pid=host alpine kill -9 <pid>`).
- **The web image must be rebuilt** for a changed `NEXT_PUBLIC_*` setting, because Next.js builds them into the bundle; `make up` rebuilds it.
- **Ports.** The control API is published on localhost only, because it can stop drones, and the profiler not at all. The design publishes `:9090` without saying where.
- **PostgreSQL is published on every interface** (`POSTGRES_PORT`, 5432), which the design's service table does not list. The drills and `psql` on this machine read it directly, and the credentials are the demo's (`fleet`/`fleet`). On a shared network, bind it to localhost in `deploy/.env.local` (`POSTGRES_PORT=127.0.0.1:5432`) or set a real password.
