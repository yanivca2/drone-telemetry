"use client";

import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { memo, useEffect, useMemo, useRef, useState } from "react";

import { ErrorBoundary } from "@/components/common/ErrorBoundary";
import { Button } from "@/components/ui/button";
import { api } from "@/lib/api";
import { LOG_BACKFILL_LINES } from "@/lib/config";
import { isDroneId } from "@/lib/droneId";
import type { LogEntry, LogLine } from "@/lib/live";
import { LogFeed } from "@/lib/logFeed";
import { type LogFilters, defaultLevel, parseLogFilters, serverFilter, writeLogFilters } from "@/lib/logFilters";
import { useLiveStream } from "@/lib/liveSocket";
import type { ResyncReason, StreamFilter } from "@/lib/socket";
import { useBufferVersion } from "@/lib/useBufferVersion";
import { useDebouncedText } from "@/lib/useDebouncedText";
import { useDocumentVisible } from "@/lib/useDocumentVisible";

import { LogTail, type LogTailHandle } from "./LogTail";
import { LogToolbar } from "./LogToolbar";

/** The divider before the reloaded lines after a reconnect. */
export const RECONNECT_NOTICE = "Reconnected; live lines during the disconnect may be missing";
/** The divider where the stream lost messages it did not report (a gap in seq). */
export const GAP_NOTICE = "Some live lines may be missing";

/** The logs subscription, while mounted; feeds the lines to feed. */
function LogStream({ filter, feed, onResync }: { filter: StreamFilter; feed: LogFeed; onResync: (reason: ResyncReason) => void }) {
  const { error } = useLiveStream("logs", filter, {
    onEvent: (data) => feed.line(data as LogLine),
    onSkipped: (count) => feed.skipped(count),
    onResync,
  });
  return error ? (
    <p role="alert" className="text-sm text-status-critical">
      The server refused these logs: {error.message}
    </p>
  ) : null;
}

/** What the log view shows if it fails to render. */
function LogViewFailed() {
  return (
    <section aria-labelledby="logs-heading" className="flex flex-col gap-3">
      <h2 id="logs-heading" className="text-lg font-semibold">
        Live logs
      </h2>
      <div role="alert" className="flex flex-wrap items-center gap-3 rounded-lg border p-4 text-sm">
        <span>Something went wrong in the live log view.</span>
        <Button size="sm" variant="outline" onClick={() => window.location.reload()}>
          Reload
        </Button>
      </div>
    </section>
  );
}

/**
 * The fleet's live log lines, with pause, severity, source and device
 * filters kept in the URL; with droneId, one drone's lines only (the Drone
 * Inspector), and no device search. If it fails to render, it shows a panel
 * to reload the page rather than take the page down.
 */
export const LiveLogView = memo(function LiveLogView(props: { droneIds?: readonly string[]; droneId?: string }) {
  return (
    <ErrorBoundary fallback={<LogViewFailed />}>
      <LogView {...props} />
    </ErrorBoundary>
  );
});

/**
 * Severity, source and a device search that names a drone filter on the
 * server: changing one resubscribes, clears the view and backfills the
 * latest stored lines over REST. Other device text filters the lines in the
 * browser. Until droneIds is known, any device text shaped like a drone ID
 * goes to the server, so a shared link loads at once; once the drones are
 * known, only theirs do. The subscription pauses while the tab is hidden;
 * coming back reloads the same way. A reconnect reloads with a divider
 * saying lines may be missing; a gap in seq adds such a divider in place.
 */
function LogView({ droneIds, droneId: locked }: { droneIds?: readonly string[]; droneId?: string }) {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const startLevel = defaultLevel(locked !== undefined);
  const filters = useMemo(() => parseLogFilters(new URLSearchParams(params.toString()), startLevel), [params, startLevel]);
  const update = (change: Partial<LogFilters>) => {
    // Locked to a drone, a device filter (say, from a link) has no say: drop it.
    const next = writeLogFilters(new URLSearchParams(params.toString()), { ...filters, ...change, ...(locked !== undefined && { device: "" }) }, startLevel).toString();
    router.replace(next ? `${pathname}?${next}` : pathname, { scroll: false });
  };
  const [text, type] = useDebouncedText(filters.device, (device) => update({ device }));

  const known = useMemo(() => new Set(droneIds), [droneIds]);
  const device = locked ?? filters.device.trim();
  const isDrone = locked !== undefined || (droneIds === undefined ? device !== "" && isDroneId(device) : known.has(device));
  const droneId = isDrone ? device : undefined;
  // The subscription keys on the filter's JSON, so a new object each render
  // does not resubscribe; the reload below keys on it the same way.
  const filter = serverFilter(filters, droneId);
  const filterKey = JSON.stringify(filter);
  const needle = droneId ? "" : device.toLowerCase();
  const match = useMemo(() => (needle ? (line: LogEntry) => line.drone_id.toLowerCase().includes(needle) : undefined), [needle]);

  const [feed] = useState(() => new LogFeed());
  useBufferVersion(feed);
  const tail = useRef<LogTailHandle>(null);
  const visible = useDocumentVisible();
  const [resyncs, setResyncs] = useState(0);
  // A reconnect resets the view at once, in the socket's own callback, so
  // the first lines on the new connection wait for the backfill rather than
  // land in the old view and be cleared with it. The reload effect then
  // backfills this generation instead of starting another.
  const reconnected = useRef<number | undefined>(undefined);
  const onResync = (reason: ResyncReason) => {
    if (reason !== "reconnect") return feed.notice(GAP_NOTICE);
    reconnected.current = feed.reset(RECONNECT_NOTICE);
    setResyncs((n) => n + 1);
  };

  // A new view: on a server-side filter change, a reconnect, and on return
  // to the tab. The subscription (LogStream, a child)
  // is made first, so its lines wait for the backfill rather than miss it.
  useEffect(() => {
    if (!visible) return;
    const gen = reconnected.current ?? feed.reset();
    reconnected.current = undefined;
    const abort = new AbortController();
    const f = JSON.parse(filterKey) as StreamFilter;
    api
      .logs({ drone_id: f.drone_id, severity: f.severity?.join(","), source: f.source as "kernel" | "agent" | undefined, limit: LOG_BACKFILL_LINES }, abort.signal)
      .then(
        (page) => feed.backfilled(gen, page.lines),
        () => {
          if (!abort.signal.aborted) feed.backfillError(gen);
        },
      );
    return () => abort.abort();
  }, [feed, filterKey, visible, resyncs]);

  // The rate line follows the stream once a second.
  useEffect(() => {
    const timer = setInterval(() => feed.tick(), 1000);
    return () => clearInterval(timer);
  }, [feed]);

  return (
    <section aria-labelledby="logs-heading" className="flex flex-col gap-3">
      <h2 id="logs-heading" className="text-lg font-semibold">
        Live logs
      </h2>
      <LogToolbar
        level={filters.level}
        source={filters.source}
        device={text}
        droneIds={droneIds ?? []}
        deviceLocked={locked !== undefined}
        paused={feed.paused}
        newLines={feed.newWhilePaused}
        onLevel={(level) => update({ level })}
        onSource={(source) => update({ source })}
        onDevice={type}
        onPause={() => feed.pause()}
        onResume={() => {
          feed.resume();
          tail.current?.jumpToLatest();
        }}
      />
      {visible && <LogStream filter={filter} feed={feed} onResync={onResync} />}
      {feed.loading && <p className="text-sm text-muted-foreground">Loading earlier lines…</p>}
      {feed.backfillFailed && <p className="text-sm text-muted-foreground">Could not load earlier lines; showing live lines only.</p>}
      {/* Not a live region: it changes every second. */}
      {feed.rate && (
        <p className="text-sm text-muted-foreground tabular-nums">
          Live rate ~{feed.rate.total.toLocaleString("en-US")} lines/s, showing {feed.rate.shown.toLocaleString("en-US")}/s; narrow the filter to see every line
        </p>
      )}
      <LogTail key={feed.generation} ref={tail} buffer={feed.lines} match={match} />
    </section>
  );
}
