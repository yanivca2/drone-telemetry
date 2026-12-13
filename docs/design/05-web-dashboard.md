# Web Dashboard — Next.js UI Design

Dec 7, 2026

## Purpose and boundaries

The dashboard shows what the server knows and sends operator actions back. It makes no decisions of its own: thresholds, alert states, command states and online/offline all come from the server. Its place in the system is described in the [high-level design](01-high-level-design.md).

|  | Web dashboard |
| --- | --- |
| Talks to | The central server only: REST under `/api` and one WebSocket at `/ws` ([central server design](03-central-server.md)) |
| Owns | Rendering, view state (filters, pause, selected drone), optimistic feedback for acknowledge and send-command |
| Does not own | Any business rule. If the UI and the server disagree, the server wins and the UI refetches |
| Views | Fleet Dashboard (`/`) and Drone Inspector (`/drones/[id]`) |

Stack: Next.js with the App Router, TypeScript, Tailwind CSS with shadcn/ui components (built on Radix) and lucide icons, TanStack Query and TanStack Virtual, Recharts (styled through shadcn/ui's chart components), and a plain ring buffer outside React for log lines (`lib/logBuffer.ts`), re-rendered at most once per animation frame.

## App structure and routing

Two routes, both client-rendered inside a thin server layout. Server-side rendering would deliver a snapshot that is already stale a second later, so pages load data in the browser and then go live.

```text
web/
  app/
    layout.tsx              providers: QueryClient, LiveSocket, toasts
    page.tsx                Fleet Dashboard
    drones/[id]/page.tsx    Drone Inspector
  components/
    fleet/                  SummaryTiles, DroneTable, AlertFeed
    logs/                   LogsPanel, LogTail, LogRow
    inspector/              DroneHeader, MetricCards, TelemetryChart, CommandPanel
    common/                 LiveBadge, StatusDot, SeverityBadge, AlertTypeBadge, BatteryBar, ThresholdValue, KpiFilterCard
  lib/
    api.ts                  typed REST client
    socket.ts               LiveSocket: connect, subscribe, reconnect, resync
    logBuffer.ts            fixed-size ring for log lines
    types.ts                generated from the server's OpenAPI spec
```

- **Contract types are generated.** The server publishes an OpenAPI spec, and `openapi-typescript` turns it into `types.ts` at build time. A field renamed on the server fails the web build, not the demo.
- **Filters live in the URL** (`?status=offline&severity=critical&q=drn-00`), so a view can be shared or reloaded without losing its filters.
- **Production build** uses `output: 'standalone'` for a small container image.

## Data and state management

Each kind of state has exactly one home. Entities live in the TanStack Query cache, log lines in a fixed ring outside React, and view settings in the URL.

| State | Home | Fed by |
| --- | --- | --- |
| Drones, fleet summary, alerts, commands, telemetry history | TanStack Query cache | REST on load; WebSocket events merged in with `setQueryData` |
| Live log lines | `logBuffer` ring (5,000 lines) held outside React | WebSocket `logs` stream; REST backfill |
| Filters, search, selected severity | URL search params | User input |
| Pause, scroll position, open panels | Component state | User input |

**Snapshot and stream without races.** A REST snapshot can arrive after a newer WebSocket event, and applying it blindly would roll the UI back. Every view loads in this order:

1. Subscribe to the stream and buffer incoming events.
2. Fetch the REST snapshot.
3. Apply buffered events newer than the snapshot. Each entity carries a `version` (its `updated_at`), and older events are ignored.
4. From then on, apply events directly, still comparing versions.

The same version check makes duplicate or reordered WebSocket events harmless, mirroring the server's own rule.

## WebSocket client

One `LiveSocket` per browser tab carries every subscription. Components ask for streams through a hook, and the socket handles reconnects and gaps so no component has to.

```ts
useLiveStream('logs', { droneId, minLevel: 'WARN', source: 'kernel' }, onLog);
useLiveStream('commands', { droneId }, onCommandUpdate);
```

| Situation | `LiveSocket` does |
| --- | --- |
| Connection drops | Reconnects with exponential backoff (`NEXT_PUBLIC_WS_BACKOFF_MIN_MS`, 0.5 s, doubling to `NEXT_PUBLIC_WS_BACKOFF_MAX_MS`, 10 s; each wait jittered down by up to half) and shows "Reconnecting" |
| Reconnected | Re-sends every active subscription, then refetches snapshots for state streams and backfills logs. The log view reloads with a divider first: "Reconnected; live lines during the disconnect may be missing" |
| Gap in `seq` | Treats state streams as stale and refetches their snapshots. The log view keeps its lines, pause and scroll position and adds a divider: "Some live lines may be missing" |
| Malformed message | Every message is checked against the protocol before any view sees it (`messages.ts`); one that fails is dropped, counted and reported on the console (at most every 10 s). Its `seq` still counts. The log view also sits in an error boundary, which shows a reload panel instead of a broken page |
| `resync` message | Refetches that stream's snapshot |
| `skipped` message | Inserts a "N lines skipped" marker in the log view, merged with the marker before it if no line came between. While skipping is continuous (markers in at least `NEXT_PUBLIC_LOG_RATE_SKIPPING_S` (3) of the last `NEXT_PUBLIC_LOG_RATE_WINDOW_S` (5) seconds), the view adds no markers and instead shows one line above the list, updated once a second: "Live rate \~N lines/s, showing M/s; narrow the filter to see every line". Markers return for bursts once skipping stops being continuous |
| No message for 30 s (`NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS`) | Assumes a dead connection and reconnects. Every message counts, and the server sends a `heartbeat` every 15 s, so a page subscribed only to quiet streams stays connected |
| `error` message | The server refused that subscription (for example `telemetry_requires_drone_id`). Its hook gets the error to show; the subscription is not retried, and the connection and other subscriptions carry on |
| Tab hidden | Pauses the `logs` subscription to save bandwidth; on return it resubscribes and backfills |
| Component unmounts | Unsubscribes. The socket closes only when the app unloads |

Subscriptions are reference-counted. Two components asking for the same stream and filter share one server subscription.

## View 1: Fleet Dashboard

The home page answers "is anything wrong?" in one glance. Counts come first, then the alert feed beside the drone list, each column as tall as its own content, with the live logs docked to the bottom of the viewport (open from the first visit, so the live lines show without a click; the operator can fold it to a bar, and the dock remembers that choice; the page scrolls above it). The alert feed shows every open alert, grouped by type, each group folding on its own.

```text
┌──────────────────────────────────────────────────────────────────────────────┐
│ Drone Fleet          [ Search drones…  ⌘K ]              ● Live · just now  ☾ │
├───────────────┬───────────────┬────────────────────────┬─────────────────────┤
│ Online        │ Offline       │ Open alerts            │ Low battery (< 20 %) │
│ 1,000 / 1,010 │ 10            │ 6   3 critical · 3 warn│ 3                    │
│ ▇▇▇▇▇▇▇▇▇▇▇▇  │               │ 3 unacknowledged > 5 m │                      │
├───────────────┴───────────────┴───────────┬────────────┴─────────────────────┤
│ Drones  1,010 of 1,010   [Filter by ID]   │ Alerts · 6 open   Collapse all ▾ │
│ Drone     Status        Battery %  °C  Al.│ ▸ ● CRITICAL Motor overheat 3    │
│ drn-0007  ● Online · 1s ▇▇▇▇ 61     95 ▲ ⚠│   drn-0007  95.0 °C  2 min  [✓]  │
│ drn-0013  ● Online · 1s ▇▇▇▇ 58     95 ▲ ⚠│   drn-0013  95.0 °C  2 min  [✓]  │
│ drn-0021  ● Online · 2s ▇▇▇▇ 55     95 ▲ ⚠│   drn-0021  95.0 °C  2 min  [✓]  │
│ drn-0001  ● Online · 1s ▇▇▇▇ 88     20   —│ ▸ ● WARN Low battery 3           │
│ …                                          │   drn-0007  18 %     2 min  Acked│
│ 1–12 of 1,010        [Previous] [Next]    │   …                              │
├───────────────────────────────────────────┴──────────────────────────────────┤
│ ▾ Logs  ● Streaming   Level [All][Info+][Warn+][Error+][Critical]  Source … │
│ 09:00:01 drn-0042 kernel WARN  motor3: temperature 71 °C …                   │
│ 09:00:01 drn-0007 kernel ERROR motor1: thermal throttle …                    │
└──────────────────────────────────────────────────────────────────────────────┘
```

The counts are as at startup with the seed data (1,000 live drones, 10 Offline, 3 Warning drones with two open alerts each).

| Area | Content | Data |
| --- | --- | --- |
| Summary tiles | Total, Online, Offline, Open alerts (Active and Acknowledged), with "N unacknowledged" under it | `GET /api/fleet/summary`, then a `summary` message on the `fleet` stream every 1 s. The open-alert count and its breakdown are counted from the alert feed, the same way the alert feed counts them, so the two never disagree; the summary's count stands in until the feed loads |
| Drone list | Drone, status pill, battery bar, motor temperature, open-alert count, last seen. Filters: status chips, ID search, "has alert". Sorted as `GET /api/drones` sorts: worst open-alert severity, then open-alert count (most first), then ID; the count is coloured by the worst severity. A click opens the Inspector | `GET /api/drones`, then `fleet` deltas (already coalesced to 4 per second) |
| Alert feed | Active and Acknowledged alerts, most severe and newest first. Each card: severity, drone, rule, current and peak value, time open | `GET /api/alerts`, then the `alerts` stream |
| Live log view | Fleet-wide tail with filters (next section) | `logs` stream + REST backfill |

- **The whole fleet without lag.** The drone list is paged: the browser holds the whole fleet, but the table renders one page of rows at a time (`NEXT_PUBLIC_TABLE_PAGE_SIZE`), so the DOM stays small. Fleet deltas are applied to the cache once per animation frame, not once per message.
- **Acknowledge is one click and optimistic.** The card switches to Acknowledged at once and rolls back with a toast if the server refuses. A resolved alert fades out of the feed over `NEXT_PUBLIC_ALERT_FADE_MS` (5 s), then leaves; one the server merged into another (`replaced`) leaves at once. The feed merges its REST snapshot with the `alerts` stream as the drone list does, by version, and a live region announces each new alert.

## Live log view

The log view's cost is fixed no matter how fast logs arrive: memory is capped at 5,000 lines, the DOM at the \~30 visible rows, and React at one render per animation frame.

**How it stays fast**

- **Ring buffer outside React.** Incoming lines go into `logBuffer`, a fixed array of 5,000 lines with head and tail indexes. Old lines are overwritten, so memory never grows.
- **One render per frame.** A `requestAnimationFrame` loop checks whether the buffer changed, and if so bumps a single version number in state. At most 60 renders per second, however many lines arrived.
- **Virtualized rows.** TanStack Virtual renders only the visible rows plus a small overscan. Rows have a fixed 24 px height and are memoised by line ID.
- **Details on demand.** A row shows time, drone, source, level and message on one line. Clicking it opens a side panel with every field (`error_code`, `flow_id`, firmware, location).
- **No leaks.** Subscriptions and the animation loop are cleaned up when the component unmounts or is hidden. Next.js keeps a route the user left mounted but hidden (`cacheComponents`), so its DOM stays while its subscriptions end. The log storm drill checks that memory does not grow after a storm, and that leaving the view leaves nothing behind (see Testing).

**Controls**

| Control | Behaviour |
| --- | --- |
| Pause / Resume | Paused, the view freezes. New lines collect in a second ring (5,000), and a counter shows "N new lines". Resume appends them and jumps to the newest |
| Auto-scroll | On while the view is at the bottom. Scrolling up, or selecting a line to read its details, turns it off and shows a "Jump to latest" button |
| Level: All / Info+ / Warn+ / Error+ / Critical | Minimum level: All shows everything (DEBUG lines are live only; the server never stores them), Info+ shows INFO and up, Warn+ shows WARN and up, Error+ shows ERROR and CRITICAL, and Critical, the highest level, shows CRITICAL alone. Sent to the server as the subscription filter, so filtered-out lines never cross the network. The fleet-wide view starts at Warn+: all levels together run to thousands of lines a second, far past what the stream sends. The drone page's one-drone view starts at Info+. A level other than its view's default is kept in the URL (`?severity=info` fleet-wide, `?severity=warn` on the drone page) |
| Device search | A drone ID (with autocomplete) becomes a server-side filter. Any other text filters the buffered lines in the browser, debounced by 250 ms |
| Source | Kernel, Agent or both; also a server-side filter |

Changing a server-side filter resubscribes, clears the buffer and backfills the latest 200 matching lines over REST, so the view is never empty after a filter change. A drone ID in the URL is a server-side filter from the first load; once the drone list has loaded, only known drone IDs are. Backfill has no DEBUG lines, because the server keeps those live-only. Lines that arrive with `late: true` show a small "late" tag.

## View 2: Drone Inspector

`/drones/[id]` shows one drone in depth: where it is and how it is doing now, how its metrics have moved over time, and the commands sent to it.

| Area | Content | Data |
| --- | --- | --- |
| Header | Drone ID, status pill, last seen ("3 s ago"), firmware, current location, boot ID | REST snapshot + `fleet` stream; location from `current` and `stale` telemetry frames |
| Metric cards | Battery, motor temperature, signal, flight status, location. A card turns amber (WARN) or red (CRITICAL) while its rule is breached, that is, while the drone has an open (Active or Acknowledged) alert of that rule, so the card follows the alert engine's thresholds, hysteresis and `for`; the severity is in words too ("Critical: motor overheat"). Before the first frame, and whenever the stream skipped frames (the snapshot is then reloaded), the cards show the newer of the live frame and the REST snapshot's latest. A value from a `stale` frame is shown dimmed, with its age ("Stale · 45 s ago"). An Offline drone's values are dimmed the same way ("Offline · 2 h ago"), whether they come from the snapshot or from the last frame before it went Offline, until a `current` frame arrives | `telemetry` stream for this drone: `current` and `stale` frames only; a `history` frame never changes a card |
| Drone alerts | This drone's open alerts, with Acknowledge | `alerts` stream, filtered |
| Telemetry chart | Tabs for Temperature, Battery and Signal; ranges 15 min, 1 h, 6 h, 24 h; a dashed line at each alert threshold. The line is each bucket's average. On 6 h and 24 h, whose buckets average minutes, a shaded band runs from each bucket's minimum to its maximum, so a short peak the average smooths away (a minute at 95 °C in a 5-minute bucket) still crosses its threshold line; the tooltip shows the average, minimum and maximum (only the extremes known, for a bucket of rollup minutes stored before the rollup kept both). A bucket with no neighbour to join shows as a dot, its band as a whisker. On 15 min and 1 h the points are raw enough to need no band, and the tooltip shows the value | REST history (bucketed); for the 15 min and 1 h ranges, live frames of every class inserted at their timestamp |
| Command panel | Send commands and watch them progress (next section) | REST + `commands` stream |
| Drone logs | The live log view, locked to this drone | `logs` stream, filtered |

- **Thresholds come from the server.** The chart reads them from `GET /api/alert-rules`, so its dashed lines always match what the alert engine uses.
- **Chart library.** Recharts: at most 500 points per series, which it draws comfortably, and it is easy to read and theme. Its times are UTC, as the live log view's.
- **Gaps stay visible.** An Offline period shows as a break in the line, not a straight segment across the gap. The operator can see when the drone was silent. The line breaks wherever two points are more than three buckets apart (at least `NEXT_PUBLIC_CHART_GAP_MIN_MS`, 30 s).
- **Late frames fill in, in place.** The `telemetry` stream carries every accepted frame with its `class` (`current`, `stale` or `history`). The chart takes all three and inserts each point at its timestamp, deduplicated by `(boot_id, seq)`, so a backlog arriving after a reconnect fills the gap instead of being appended at the end. Live frames are folded into the history's buckets (each history point carries its `samples`, so the average stays exact), so the line never holds more points than buckets; only frames that arrived after the history was read are added, as it counts the earlier ones. A skip, resync or reconnect reloads the history. The 6 h and 24 h ranges take no live frames and reload their history every `NEXT_PUBLIC_CHART_RELOAD_MS` (1 min). Cards and header take only `current` and `stale` frames.

## Command panel and async UX

A click on a command never waits on the drone. The row appears instantly as Sending, becomes Pending when the server answers `202`, and then follows each state the server pushes until the command is final.

**Sending**

1. The click creates an `Idempotency-Key` (a UUID) and adds a "Sending" row at once.
2. `POST /api/drones/{id}/commands` returns `202` with the Pending command; the row takes its `command_id`.
3. If the POST fails, the row shows "Not sent" with Retry. Retry reuses the same key, so a request that did reach the server is not sent twice.
4. The buttons stay usable while earlier commands are in flight. A double click within 500 ms reuses the key and therefore sends nothing new.

**Watching**

| State | Row shows |
| --- | --- |
| Pending | Grey, with a live timer ("waiting 4 s") |
| Delivered | Blue, with the time the drone acknowledged receipt |
| Completed | Green, with the total time |
| Failed | Red, with the drone's reason (for example "interval out of range" or "expired") |
| Timed Out | Amber: "No final answer from the drone within 30 s", and any report that came after the deadline ("drone reported completed 0.4 s after the deadline") |

**Inputs**

- **Return to Base:** a single button.
- **Set Reporting Interval:** a number field in seconds (0.2–60) with inline validation matching the server's range. The server still validates, and its answer is the one shown.
- **Offline drone:** a warning above the buttons says commands will probably time out. Sending is still allowed.

The panel lists the drone's last 20 commands from REST, so the Inspector shows history even before anything is sent.

## Loading, error and reconnect states

The operator can always tell whether what they see is live. Every failure has a visible state, and the UI recovers without a page reload.

| Situation | UI shows | Recovery |
| --- | --- | --- |
| First load | Skeleton tiles and rows | Replaced as each REST call returns |
| WebSocket reconnecting | Amber "Reconnecting" badge in the header; "last updated" times stop advancing | Automatic; snapshots refetched on reconnect |
| Server unreachable | Error panel with Retry | TanStack Query retries 3 times with backoff first |
| Server reports degraded health | Thin banner: "Live data may be delayed" | Clears when `/readyz` is healthy |
| Acknowledge on a resolved alert (`409`) | Toast: "Already resolved" | Alert refetched; resolved state shown |
| Acknowledge fails otherwise | Optimistic change rolled back; toast with Retry | Manual retry |
| Command POST fails | Row shows "Not sent" with Retry | Retry reuses the idempotency key |
| Logs skipped | A burst: divider row, "312 lines skipped". Continuous skipping: the rate line above the list instead | Narrow the filter to see every line |
| Unknown drone ID | Not-found page with a link to the fleet | — |

## Visual design

The team said visual polish is a lower priority than responsiveness and memory safety, so the look comes from a standard component kit rather than custom work: clean and modern, at little cost. It is set up once, before the first real view (plan task E6.0), and finished in a one-day polish pass (E12.6).

- **Kit.** shadcn/ui components (tables, badges, tabs, dialogs, tooltips, skeletons), `sonner` for toasts, lucide icons and the Geist font. Charts use Recharts through shadcn/ui's chart wrappers, so they match the rest of the UI. No custom chart library and no elaborate CSS.
- **Design tokens.** Colours, radii and spacing are CSS variables. Four status colours carry meaning everywhere: Nominal, Warning, Critical and Offline. Status is never shown by colour alone: pills also carry a label and an icon.
- **Themes.** Dark by default, which suits a monitoring screen, with a light theme behind a toggle in the top bar.
- **App shell.** A top bar with the product name, the ⌘K drone search (a dialog listing drones as the ID is typed), the `LiveBadge` and the theme toggle, above the page content.
- **Responsive layout.** On desktop (1,440 px) the Fleet Dashboard shows the KPI cards in one row, the drone table and the alert panel side by side, top-aligned and each as tall as its own content, and the log panel docked to the bottom of the viewport. On tablet (768 px) the alert panel moves below the table. On phone (under 768 px) the cards form a 2 × 2 grid and the alerts, drones and logs become tabs; the table becomes a list of tappable cards with "Load more". The drone page's readings form a 2 × 2 grid with the location as a full row, its sections become tabs (Overview, Commands with a Details list, Logs), and Return to base sits in a bar fixed to the bottom. Every tap target is at least 44 px.
- **Accessibility.** Text meets WCAG AA contrast in both themes, every control is reachable by keyboard with a visible focus ring, and live regions announce new alerts.

## Testing

The UI tests focus on the two hardest requirements: the log view under heavy load, and commands and alerts staying consistent with the server.

| Test | Checks | Tooling |
| --- | --- | --- |
| Log view under load | 50,000 synthetic lines: the DOM never holds more than \~60 rows, the buffer never exceeds 5,000, the pause counter is exact, auto-scroll stops when scrolled up | Vitest + Testing Library |
| Socket client | Reconnect with backoff, re-subscribe, `seq` gap triggers refetch, `resync` and `skipped` handled | Vitest + `mock-socket` |
| Snapshot vs. stream | A late REST snapshot never overwrites a newer WebSocket event | Vitest |
| Late telemetry | An out-of-order frame lands in the right place in the chart; a `history` frame never changes a card; a `stale` value, and an Offline drone's value until a `current` frame, is dimmed with its age | Vitest |
| Optimistic actions | Acknowledge rolls back on error; command rows reach every final state; retry reuses the idempotency key | Vitest + MSW |
| End-to-end smoke | Against the Compose stack: counts appear, an alert is acknowledged, Return to Base reaches Completed | Playwright |
| Performance budget | During a log storm against the running stack (5 minutes; 2 in make e2e), the main thread runs no task of 50 ms or more (a long task, which would hold up frames) and 95% of animation frames come within 25 ms of the one before (60 Hz is one every 16.7 ms; the slack absorbs a busy test machine), and the DOM holds a bounded number of rows. Memory does not grow: after the storm, sampled after a forced garbage collection once a minute (10 samples; 3 in make e2e), the last heap is no more than 3 MB above the plateau (the mean of the first two samples) and event listeners and DOM nodes no more than 25% above theirs, with no upward trend in the 10-sample run (heap under 250 KB a minute, listeners under 15, DOM nodes under 150). Leaving the view leaves nothing behind: against the same page before the storm, event listeners outside the hidden dashboard match exactly, its own listeners within 20% and the DOM nodes within 10%, the heap within 3 MB, the open subscriptions are the same and no log line arrives | Playwright with Chrome DevTools Protocol heap metrics (automated); React Profiler for investigation |
| Accessibility | No axe violations on the app shell, the Fleet Dashboard and the Drone Inspector, in both themes | vitest-axe; axe-core in Playwright |
| Visual layout | Screenshots at phone (375 px), tablet (768 px) and desktop (1,440 px) widths match the approved baselines, using mocked API data with live values masked | Playwright screenshot comparison + MSW |
| Coverage | Aim for 100% of hand-written components, hooks and stores; the report joins the project-wide make coverage report | Vitest with V8 coverage |
