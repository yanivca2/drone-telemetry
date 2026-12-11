# Web dashboard (Next.js)

## What it is

The operator's view of the fleet, at the end of the pipeline. It talks only to the central server ([../internal](../internal/README.md)): REST under `/api` for snapshots and actions, and one WebSocket at `/ws` for everything that changes after that. It makes no decisions of its own; alert states, command states, thresholds and online/offline all come from the server. Two routes:

- **Fleet Dashboard** (`/`, [components/fleet](components/fleet/)): four KPI cards that filter the drone table, the table (12 a page, sortable) beside the alerts grouped by type (every row shown, each group folding on its own, one-click and bulk Acknowledge), each column as tall as its own content, and the live log panel docked to the bottom of the viewport, open from the first visit, folding to a bar and remembering that choice.
- **Drone page** (`/drones/[id]`, [components/inspector](components/inspector/)): the drone's name with its presence and worst alert, Return to base, five reading cards, the telemetry card, its open alerts, the Commands card (reporting interval and history) and its live logs.

Both pages have a phone layout under 768 px ([lib/useMediaQuery.ts](lib/useMediaQuery.ts)): the dashboard's alerts, drones (as tappable cards, `DroneCards`) and logs become tabs; the drone page's sections become Overview, Commands (with a Details list) and Logs tabs, with Return to base in a bar fixed to the bottom.

| Path | Job |
| --- | --- |
| [app/](app/) | The two routes and the root layout (Next.js App Router) |
| [components/fleet](components/fleet/), [components/inspector](components/inspector/), [components/logs](components/logs/) | The views: KPI filter cards, drone table, alert panel; header, reading cards, chart, command panel; the shared `LogsPanel` |
| [components/shell](components/shell/), [components/common](components/common/) | The top bar (the ⌘K drone search, live badge, health banner, theme toggle) and the shared pieces: `LiveBadge`, `StatusDot`, `BatteryBar`, `ThresholdValue`, `AlertTypeBadge`, `SeverityBadge`, `KpiFilterCard` |
| [components/ui](components/ui/) | shadcn/ui kit components, copied in by `shadcn add` |
| [lib/socket.ts](lib/socket.ts), [lib/liveSocket.tsx](lib/liveSocket.tsx), [lib/messages.ts](lib/messages.ts) | `LiveSocket`: one WebSocket per tab, shared subscriptions, reconnect, gap detection, message validation; the React provider and `useLiveStream` |
| [lib/logBuffer.ts](lib/logBuffer.ts), [lib/logFeed.ts](lib/logFeed.ts), [lib/useBufferVersion.ts](lib/useBufferVersion.ts) | The fixed log ring outside React, pause and dividers, and one render per animation frame |
| [lib/useFleet.ts](lib/useFleet.ts), [lib/useAlerts.ts](lib/useAlerts.ts), [lib/useDrone.ts](lib/useDrone.ts), [lib/useCommands.ts](lib/useCommands.ts), [lib/versions.ts](lib/versions.ts) | Snapshot plus stream for each entity, merged by `version` in the TanStack Query cache |
| [lib/api.ts](lib/api.ts), [lib/types.ts](lib/types.ts) | The REST client; types generated from the server's OpenAPI spec |
| [e2e/](e2e/) | Playwright browser tests and drills against the running stack |

## Design

- [05-web-dashboard.md](../docs/design/05-web-dashboard.md): app structure, data and state management, the WebSocket client, both views, the live log view, accessibility and tests.
- [01-high-level-design.md](../docs/design/01-high-level-design.md): the server–dashboard contracts.
- [03-central-server.md](../docs/design/03-central-server.md), "WebSocket broker" and "Dashboard REST API": the protocol the dashboard speaks.

## Build, run and test

Needs Node.js 26 or later and pnpm. Run from the repository root with `--dir web`, or inside `web/` without it:

```sh
pnpm --dir web install                            # dependencies
pnpm --dir web dev                                # development server on http://localhost:3000, against the server at NEXT_PUBLIC_API_URL
pnpm --dir web lint                               # ESLint
pnpm --dir web typecheck                          # lib/types.ts from the OpenAPI spec, route types, then tsc
pnpm --dir web test                               # Vitest (test:watch for watch mode)
pnpm --dir web coverage                           # Vitest with V8 coverage, report in web/coverage/index.html
pnpm --dir web exec playwright install chromium   # once, for the browser tests
pnpm --dir web e2e                                # Playwright against the stack from make up
pnpm --dir web build                              # production build (standalone)
```

`make e2e` runs the browser tests with the drills, and `make e2e-only SPECS="fleet"` runs chosen specs on the running stack. The root README's [Work on the web dashboard](../README.md#work-on-the-web-dashboard) covers the component kit and design tokens.

## Configuration

Every setting is read in [lib/config.ts](lib/config.ts) and built into the bundle at build time (`NEXT_PUBLIC_*`), so changing one needs a rebuild of the web image: `make up` rebuilds it.

| Variable | Default | What it sets |
| --- | --- | --- |
| `NEXT_PUBLIC_API_URL` | `http://localhost:8080` | The server's address as the browser sees it; the server's `WS_ALLOWED_ORIGINS` must allow this dashboard's origin |
| `NEXT_PUBLIC_WS_BACKOFF_MIN_MS` / `NEXT_PUBLIC_WS_BACKOFF_MAX_MS` | `500` / `10000` | Reconnect backoff, doubling, each wait jittered down by up to half |
| `NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS` | `30000` | No message for this long (heartbeats included) means a dead socket |
| `NEXT_PUBLIC_LOG_BUFFER_LINES` | `5000` | Lines the log view keeps, and again while paused |
| `NEXT_PUBLIC_LOG_BACKFILL_LINES` | `200` | Stored lines loaded after a filter change, reconnect or return to the tab |
| `NEXT_PUBLIC_LOG_RATE_WINDOW_S` / `NEXT_PUBLIC_LOG_RATE_SKIPPING_S` | `5` / `3` | When skipping is continuous, one rate line replaces the "lines skipped" dividers |
| `NEXT_PUBLIC_FLEET_RECONCILE_MS` | `5000` | How long the drone list may disagree with the summary's total before it reloads |
| `NEXT_PUBLIC_ALERT_FADE_MS` | `5000` | How long a resolved alert fades in the feed |
| `NEXT_PUBLIC_CHART_RELOAD_MS` / `NEXT_PUBLIC_CHART_GAP_MIN_MS` / `NEXT_PUBLIC_CHART_LIVE_FRAMES` | `60000` / `30000` / `4000` | Chart history reload for 6 h and 24 h; the shortest silence drawn as a gap; live frames kept for 15 min and 1 h |
| `NEXT_PUBLIC_HEALTH_POLL_MS` | `5000` | How often the health banner asks `/readyz` |
| `NEXT_PUBLIC_LIVE_STALE_MS` | `10000` | The live badge turns amber when the last message from the server (heartbeats included) is older than this, on a page that subscribes to a stream; a page with no subscription expects no data and stays Live |
| `NEXT_PUBLIC_ALERT_AGE_WARN_MS` | `300000` | An alert's age shows amber past this, and it counts as "unacknowledged > 5 min" on the dashboard |
| `NEXT_PUBLIC_TABLE_PAGE_SIZE` | `12` | Drones per page of the drone table, and per "Load more" of the phone's cards; 12 keeps the table and the log panel on one desktop screen |
| `NEXT_PUBLIC_LOG_SUMMARY_WINDOW_MS` | `300000` | The window of the collapsed log panel's summary ("Last 5 min: …") |
| `BASE_URL` | `http://localhost:3000` | Where Playwright points (tests only) |

## Tests

Component tests use Vitest, Testing Library, MSW for REST, and a fake WebSocket server ([test/fakeLiveServer.ts](test/fakeLiveServer.ts)). Browser tests use Playwright with axe-core against the stack.

| Test | Kind | What it proves |
| --- | --- | --- |
| [lib/socket.test.ts](lib/socket.test.ts) | component | `LiveSocket`: shared, reference-counted subscriptions; reconnect with jittered backoff, then resubscribe and reload; a `seq` gap reloads; malformed messages dropped and counted; refused subscriptions not retried |
| [lib/liveSocket.test.tsx](lib/liveSocket.test.tsx) | component | The provider connects while mounted; `useLiveStream` subscribes while shown, follows new handlers, and passes `skipped`, `resync` and refusals on |
| [lib/messages.test.ts](lib/messages.test.ts) | contract | Every server message kind is checked before a view sees it; anything else is refused |
| [lib/logBuffer.test.ts](lib/logBuffer.test.ts) | unit, property | The ring never exceeds its capacity and matches a plain array's last-n window for any sequence of pushes and clears |
| [lib/logFeed.test.ts](lib/logFeed.test.ts) | unit | Pause and resume count new lines exactly; dividers merge and land where the stream is; reconnect notices; a line delivered twice shows twice |
| [lib/useFleet.test.tsx](lib/useFleet.test.tsx), [lib/useAlerts.test.ts](lib/useAlerts.test.ts), [lib/useDrone.test.tsx](lib/useDrone.test.tsx), [lib/useCommands.test.ts](lib/useCommands.test.ts), [lib/versions.test.ts](lib/versions.test.ts) | component | Snapshot and stream merge by version, so a late snapshot or a repeated event never rolls a view back; a drone missed by paging arrives whole with its next delta; the list reloads when it disagrees with the total; commands keep their furthest state |
| [lib/history.test.ts](lib/history.test.ts) | unit | Live frames fold into the chart's buckets at their timestamp, deduplicated by `(boot, seq)`; gaps; min–max bands |
| [lib/api.test.ts](lib/api.test.ts), [lib/config.test.ts](lib/config.test.ts), [lib/fleetFilters.test.ts](lib/fleetFilters.test.ts), [lib/logFilters.test.ts](lib/logFilters.test.ts), [lib/droneId.test.ts](lib/droneId.test.ts), [lib/useDocumentVisible.test.tsx](lib/useDocumentVisible.test.tsx), [lib/dockState.test.ts](lib/dockState.test.ts) | unit | The REST client and its problems; setting defaults; filters in the URL; drone IDs; tab visibility; the docked log panel's remembered state |
| [components/logs/LogTail.test.tsx](components/logs/LogTail.test.tsx) | component | 50,000 lines: the DOM holds about 60 rows and the buffer 5,000; one render per frame; scroll position kept as old lines drop out; follow and stop following |
| [components/logs/LogsPanel.test.tsx](components/logs/LogsPanel.test.tsx) | component | Backfill then live lines, without duplicates; `skipped` dividers and late tags; level and source filters sent to the server; a device or text filter; pause, resume and the pill; auto-pause on scrolling up or selecting a line; collapse to a summary and expand; the docked variant (the same controls, lines and list height as inline, a bar with "Open logs" until opened, the state remembered in localStorage, a spacer the dock's height); phone rows; unsubscribes when unmounted |
| [components/fleet/](components/fleet/) (`FleetDashboard`, `DroneTable`, `DroneCards`, `AlertFeed`, `SummaryTiles`) | component | Counts and every drone from the snapshot; KPI cards that filter the table and write the URL; 12 rows a page, sortable headers, a Columns menu, filter badges; alerts grouped by type with Ack all, selection and bulk acknowledge, every row shown, groups folding on their own with Collapse all and Expand all, a sort select; the Open alerts card, its breakdown and the panel counting the same feed; optimistic acknowledge with a toast that rolls back on error; resolved alerts fade; new alerts announced; errors with Retry; on a phone, the tabs, the drone cards with Sort and Load more; no axe violations |
| [components/inspector/](components/inspector/) (`DroneView`, `DroneHeader`, `MetricCards`, `DroneAlerts`, `TelemetryChart`, `CommandPanel`) | component | The header's presence and worst-alert badges, Return to base and the copy buttons; cards turn amber or red with their threshold, stale and Offline values dim with their age, history frames never change a card; each alert's reading, peak and since-when, with Acknowledge; the chart's metric tabs, range toggles, legend, threshold band, gaps and min–max bands; the reporting-interval field with the current interval, and a command from Sending to Completed, matched by `Idempotency-Key`, sent once per double click, with a toast when the server takes it or refuses it |
| [components/shell/](components/shell/), [components/common/](components/common/) | component | Keyboard order; the ⌘K search (drones, actions, keyboard, any well-formed ID); the health banner while degraded; the theme toggle without a hydration mismatch; the live badge (fresh, stale only with a subscription, reconnecting), status dots, battery bars, threshold values, alert type and severity badges, KPI filter cards |
| [app/page.test.tsx](app/page.test.tsx), [app/drones/\[id\]/page.test.tsx](app/drones/%5Bid%5D/page.test.tsx) | component | Each route renders on the live socket, has no axe violations, and an unknown or malformed drone ID gets the not-found page |
| [test/fakeLiveServer.test.ts](test/fakeLiveServer.test.ts) | unit | The fake WebSocket server the other tests use |
| [e2e/smoke.spec.ts](e2e/smoke.spec.ts) | browser | The counts appear, an alert is acknowledged, and Return to Base reaches Completed (CI runs it on every push to `main`) |
| [e2e/fleet.spec.ts](e2e/fleet.spec.ts), [e2e/home.spec.ts](e2e/home.spec.ts), [e2e/live.spec.ts](e2e/live.spec.ts), [e2e/inspector.spec.ts](e2e/inspector.spec.ts) | browser | 1,000 drones paged 12 at a time; the KPI cards filter the table and write the URL; sortable headers and alert types; the docked log panel remembering its state, the top-aligned columns, every alert row with Collapse all, the KPI count matching the panel's; the phone tabs and cards; the ⌘K search; live kernel lines and telemetry; an anomalous drone's chart crossing its threshold with its alert |
| [e2e/visual.spec.ts](e2e/visual.spec.ts) | browser | Screenshots and axe at phone, tablet and desktop widths |
| [e2e/logstorm.drill.spec.ts](e2e/logstorm.drill.spec.ts), [e2e/presence.drill.spec.ts](e2e/presence.drill.spec.ts), [e2e/kernel-restart.drill.spec.ts](e2e/kernel-restart.drill.spec.ts), [e2e/db-outage.drill.spec.ts](e2e/db-outage.drill.spec.ts) | e2e (browser drills) | The log view stays responsive with flat memory through a storm; a killed drone goes Offline and back; a crashed generator's logs resume within 5 s; a database outage shows the banner and recovers by itself. They break part of the stack, so Playwright runs them last, one at a time |

**Coverage:** 100% of the dashboard's lines, from `make coverage` (Vitest's V8 provider). Left out: the shadcn/ui kit in `components/ui/`, the generated `lib/types.ts`, and `app/layout.tsx`, whose `next/font` imports only Next's build can load.

## Implementation notes

- **No Zustand.** The design names Zustand for the log buffer. The buffer is a plain ring class ([lib/logBuffer.ts](lib/logBuffer.ts)) with a version number, and [lib/useBufferVersion.ts](lib/useBufferVersion.ts) re-renders once per animation frame when it changed. That gives the same "outside React, one render per frame" behaviour without a store library.
- **More structure than the design's sketch.** The socket's React side lives in [lib/liveSocket.tsx](lib/liveSocket.tsx) (provider, `useLiveStream`, `useConnectionState`, `useLastMessageAt`), message validation in [lib/messages.ts](lib/messages.ts), and the top bar in [components/shell](components/shell/). The log view is one shared `LogsPanel` (header with the filters, the virtualised tail and a details panel), used by both pages; its `variant` only changes the container: `docked` (fixed to the bottom of the desktop dashboard, open until the operator folds it to a bar, the choice kept in localStorage by [lib/dockState.ts](lib/dockState.ts)) or `inline` (a card in the page flow).
- **Hidden routes stay mounted.** With `cacheComponents` on (Next.js 16), a route the user leaves stays mounted but hidden (React Activity). Its effects, subscriptions and animation loop are cleaned up, but its DOM stays; the log-storm drill checks that leaving the view leaves nothing running.
- **Retry shows the skeleton.** As the design asks, a failed load shows an error panel with Retry after TanStack Query's own three retries. In TanStack Query v5, Retry clears the error at once, so the retried load shows its skeleton again; there is no separate retrying state, and the design asks for none.
- **Screenshot baselines are macOS-only** ([e2e/visual.spec.ts-snapshots](e2e/visual.spec.ts-snapshots/)): fonts render differently on Linux, so CI runs only the smoke test.
- **Accessibility scans skip alert cards that are fading out**, through [e2e/axe.ts](e2e/axe.ts): their colours are mid-animation, so a scan would measure a passing frame, not the page.
