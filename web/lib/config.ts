/**
 * The central server's address for the browser (NEXT_PUBLIC_API_URL). Next.js
 * inlines it at build time, so changing it needs a rebuild. An empty value
 * falls back to the default.
 */
export const API_URL = apiUrlFrom(process.env.NEXT_PUBLIC_API_URL);

/**
 * The live socket's reconnect backoff: the first wait and the longest, in
 * milliseconds (NEXT_PUBLIC_WS_BACKOFF_MIN_MS, NEXT_PUBLIC_WS_BACKOFF_MAX_MS;
 * inlined at build time like NEXT_PUBLIC_API_URL).
 */
export const WS_BACKOFF_MIN_MS = intFrom(process.env.NEXT_PUBLIC_WS_BACKOFF_MIN_MS, 500);
export const WS_BACKOFF_MAX_MS = intFrom(process.env.NEXT_PUBLIC_WS_BACKOFF_MAX_MS, 10_000);

/**
 * How long the live socket waits without any message, heartbeats included
 * (the server sends one every WS_PING_INTERVAL, 15 s), before it takes the
 * connection for dead and reconnects (NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS).
 */
export const WS_IDLE_TIMEOUT_MS = intFrom(process.env.NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS, 30_000);

/**
 * How many lines the live log view keeps, in its ring and while paused
 * (NEXT_PUBLIC_LOG_BUFFER_LINES; inlined at build time).
 */
export const LOG_BUFFER_LINES = intFrom(process.env.NEXT_PUBLIC_LOG_BUFFER_LINES, 5000);

/**
 * How many stored lines the live log view loads over REST after a filter
 * change, a reconnect or a return to the tab (NEXT_PUBLIC_LOG_BACKFILL_LINES;
 * inlined at build time). The server caps it at API_LOG_LIMIT_MAX.
 */
export const LOG_BACKFILL_LINES = intFrom(process.env.NEXT_PUBLIC_LOG_BACKFILL_LINES, 200);

/**
 * How long the drone list may hold a different number of drones than the
 * fleet summary's total before it reloads (NEXT_PUBLIC_FLEET_RECONCILE_MS;
 * inlined at build time): a safety net for a drone that paging missed and
 * no fleet delta has brought yet.
 */
export const FLEET_RECONCILE_MS = intFrom(process.env.NEXT_PUBLIC_FLEET_RECONCILE_MS, 5000);

/**
 * How long a resolved alert stays in the alert feed, fading out, before it
 * leaves (NEXT_PUBLIC_ALERT_FADE_MS; inlined at build time).
 */
export const ALERT_FADE_MS = intFrom(process.env.NEXT_PUBLIC_ALERT_FADE_MS, 5000);

/**
 * The Drone Inspector's telemetry chart (NEXT_PUBLIC_CHART_*; inlined at
 * build time): how often the 6 h and 24 h ranges reload their history; the
 * shortest silence drawn as a gap (a gap is also at least three buckets);
 * and how many live frames the chart keeps for the 15 min and 1 h ranges.
 */
export const CHART_RELOAD_MS = intFrom(process.env.NEXT_PUBLIC_CHART_RELOAD_MS, 60_000);
export const CHART_GAP_MIN_MS = intFrom(process.env.NEXT_PUBLIC_CHART_GAP_MIN_MS, 30_000);
export const CHART_LIVE_FRAMES = intFrom(process.env.NEXT_PUBLIC_CHART_LIVE_FRAMES, 4000);

/**
 * The live log view's rate line (NEXT_PUBLIC_LOG_RATE_*; inlined at build
 * time): skipping is continuous when skipped markers came in at least
 * LOG_RATE_SKIPPING_S of the last LOG_RATE_WINDOW_S seconds; the view then
 * shows the stream's rate over that window instead of dividers.
 */
export const LOG_RATE_WINDOW_S = intFrom(process.env.NEXT_PUBLIC_LOG_RATE_WINDOW_S, 5);
export const LOG_RATE_SKIPPING_S = intFrom(process.env.NEXT_PUBLIC_LOG_RATE_SKIPPING_S, 3);

/**
 * How often the dashboard asks the server's /readyz, for its "Live data may
 * be delayed" banner (NEXT_PUBLIC_HEALTH_POLL_MS; inlined at build time).
 */
export const HEALTH_POLL_MS = intFrom(process.env.NEXT_PUBLIC_HEALTH_POLL_MS, 5000);

/** A positive whole number from value (milliseconds, lines), or def if it is not one. */
export function intFrom(value: string | undefined, def: number): number {
  const n = Number(value?.trim() || NaN);
  return Number.isInteger(n) && n > 0 ? n : def;
}

export function apiUrlFrom(value: string | undefined): string {
  return value?.trim() || "http://localhost:8080";
}

/** The live WebSocket URL for a server address: http becomes ws, https becomes wss. */
export function liveSocketUrl(apiUrl: string = API_URL): string {
  const url = new URL(apiUrl);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  url.pathname = `${url.pathname.replace(/\/+$/, "")}/ws`;
  url.search = "";
  url.hash = "";
  return url.toString();
}

/**
 * How long the live badge counts data as fresh after the last message from
 * the server, heartbeats included (NEXT_PUBLIC_LIVE_STALE_MS; inlined at
 * build time): older than this, it turns amber and says so.
 */
export const LIVE_STALE_MS = intFrom(process.env.NEXT_PUBLIC_LIVE_STALE_MS, 10_000);

/**
 * How long an alert may stay unacknowledged before its age is shown amber
 * and it counts as "unacknowledged > 5 min" on the dashboard
 * (NEXT_PUBLIC_ALERT_AGE_WARN_MS; inlined at build time).
 */
export const ALERT_AGE_WARN_MS = intFrom(process.env.NEXT_PUBLIC_ALERT_AGE_WARN_MS, 300_000);

/**
 * Drones per page of the drone table, and per "Load more" of the phone's
 * cards (NEXT_PUBLIC_TABLE_PAGE_SIZE; inlined at build time): 12 rows, so
 * the table and the log panel share a desktop screen.
 */
export const TABLE_PAGE_SIZE = intFrom(process.env.NEXT_PUBLIC_TABLE_PAGE_SIZE, 12);

/** Alerts an alert group shows before "Show N more" (NEXT_PUBLIC_ALERT_GROUP_ROWS; inlined at build time). */
export const ALERT_GROUP_ROWS = intFrom(process.env.NEXT_PUBLIC_ALERT_GROUP_ROWS, 5);

/**
 * The window of the collapsed log panel's summary, "Last 5 min: 1 critical ·
 * 9 warn" (NEXT_PUBLIC_LOG_SUMMARY_WINDOW_MS; inlined at build time).
 */
export const LOG_SUMMARY_WINDOW_MS = intFrom(process.env.NEXT_PUBLIC_LOG_SUMMARY_WINDOW_MS, 300_000);
