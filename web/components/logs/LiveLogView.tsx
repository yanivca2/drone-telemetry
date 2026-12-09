"use client";

import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { useEffect, useMemo, useRef, useState } from "react";

import { api } from "@/lib/api";
import { LOG_BACKFILL_LINES } from "@/lib/config";
import type { LogEntry, LogLine } from "@/lib/live";
import { LogFeed } from "@/lib/logFeed";
import { type LogFilters, parseLogFilters, serverFilter, writeLogFilters } from "@/lib/logFilters";
import { useLiveStream } from "@/lib/liveSocket";
import type { StreamFilter } from "@/lib/socket";
import { useBufferVersion } from "@/lib/useBufferVersion";
import { useDebouncedText } from "@/lib/useDebouncedText";
import { useDocumentVisible } from "@/lib/useDocumentVisible";

import { LogTail, type LogTailHandle } from "./LogTail";
import { LogToolbar } from "./LogToolbar";

/** The logs subscription, while mounted; feeds the lines to feed. */
function LogStream({ filter, feed, onResync }: { filter: StreamFilter; feed: LogFeed; onResync: () => void }) {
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

/**
 * The fleet's live log lines, with pause, severity, source and device
 * filters kept in the URL. Severity, source and a device search that names
 * a known drone (droneIds) filter on the server: changing one resubscribes,
 * clears the view and backfills the latest stored lines over REST. Other
 * device text filters the lines in the browser. Until droneIds is known, a
 * device search waits rather than load the whole fleet first. The
 * subscription pauses while the tab is hidden; coming back reloads the same
 * way.
 */
export function LiveLogView({ droneIds }: { droneIds?: readonly string[] }) {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const filters = useMemo(() => parseLogFilters(new URLSearchParams(params.toString())), [params]);
  const update = (change: Partial<LogFilters>) => {
    const next = writeLogFilters(new URLSearchParams(params.toString()), { ...filters, ...change }).toString();
    router.replace(next ? `${pathname}?${next}` : pathname, { scroll: false });
  };
  const [text, type] = useDebouncedText(filters.device, (device) => update({ device }));

  const known = useMemo(() => new Set(droneIds), [droneIds]);
  const device = filters.device.trim();
  // Whether device names a drone is known once the drones are.
  const ready = device === "" || droneIds !== undefined;
  const droneId = known.has(device) ? device : undefined;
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

  // A new view: on a server-side filter change, a resync (reconnect or a
  // loss), and on return to the tab. The subscription (LogStream, a child)
  // is made first, so its lines wait for the backfill rather than miss it.
  useEffect(() => {
    if (!visible || !ready) return;
    const gen = feed.reset();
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
  }, [feed, filterKey, visible, ready, resyncs]);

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
      {visible && ready && <LogStream filter={filter} feed={feed} onResync={() => setResyncs((n) => n + 1)} />}
      {feed.loading && <p className="text-sm text-muted-foreground">Loading earlier lines…</p>}
      {feed.backfillFailed && <p className="text-sm text-muted-foreground">Could not load earlier lines; showing live lines only.</p>}
      <LogTail key={feed.generation} ref={tail} buffer={feed.lines} match={match} />
    </section>
  );
}
