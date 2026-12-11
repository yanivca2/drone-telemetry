"use client";

import { ArrowDown, ChevronRight, Pause, Play, Search } from "lucide-react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { type RefObject, memo, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";

import { ErrorBoundary } from "@/components/common/ErrorBoundary";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { api } from "@/lib/api";
import { LOG_BACKFILL_LINES, LOG_SUMMARY_WINDOW_MS } from "@/lib/config";
import { useDockOpen } from "@/lib/dockState";
import { isDroneId } from "@/lib/droneId";
import type { LogEntry, LogLine } from "@/lib/live";
import type { LogBuffer } from "@/lib/logBuffer";
import { LogFeed, type LogItem, isLine } from "@/lib/logFeed";
import { type LogFilters, type MinLevel, type SourceFilter, defaultLevel as viewDefaultLevel, minLevels, parseLogFilters, serverFilter, sources, writeLogFilters } from "@/lib/logFilters";
import { useLiveStream } from "@/lib/liveSocket";
import type { ResyncReason, StreamFilter } from "@/lib/socket";
import { useBufferVersion } from "@/lib/useBufferVersion";
import { useDebouncedText } from "@/lib/useDebouncedText";
import { useDocumentVisible } from "@/lib/useDocumentVisible";
import { useIsDesktop } from "@/lib/useMediaQuery";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

import { LOG_ROW_HEIGHT, LOG_ROW_HEIGHT_NARROW } from "./LogRow";
import { LogTail, type LogTailHandle } from "./LogTail";

/** The divider before the reloaded lines after a reconnect. */
export const RECONNECT_NOTICE = "Reconnected; live lines during the disconnect may be missing";
/** The divider where the stream lost messages it did not report (a gap in seq). */
export const GAP_NOTICE = "Some live lines may be missing";

/**
 * How the panel sits on the page: inline, a rounded card in the page flow
 * (the drone page, the phone layouts); docked, fixed to the bottom of the
 * viewport, full width (the desktop dashboard), open until closed and
 * remembering that. Only the container differs: filters, levels, pause,
 * the lines and the list's height are the same.
 */
export type LogsPanelVariant = "inline" | "docked";

export type LogsPanelProps = {
  variant?: LogsPanelVariant;
  /** Locks the panel to one drone's lines (its page): the device filter shows it and cannot be edited. */
  device?: string;
  /** The minimum level the panel starts at; everything for one drone, Warn+ fleet-wide. */
  defaultLevel?: MinLevel;
  /** Start as one bar with a summary, with the list closed (inline; the docked panel starts open and remembers its state instead). */
  defaultCollapsed?: boolean;
  /** The fleet's drone IDs, suggested by the device filter; one of them filters on the server. */
  droneIds?: readonly string[];
};

/** The logs subscription, while mounted; feeds the lines to feed. */
function LogStream({ filter, feed, onResync }: { filter: StreamFilter; feed: LogFeed; onResync: (reason: ResyncReason) => void }) {
  const { error } = useLiveStream("logs", filter, {
    onEvent: (data) => feed.line(data as LogLine),
    onSkipped: (count) => feed.skipped(count),
    onResync,
  });
  return error ? (
    <p role="alert" className="border-t px-4 py-2 text-sm text-status-critical">
      The server refused these logs: {error.message}
    </p>
  ) : null;
}

/** What the panel shows if it fails to render. */
function LogsPanelFailed() {
  return (
    <Card role="region" aria-labelledby="logs-heading" className="gap-0 py-0">
      <h2 id="logs-heading" className="px-4 py-3 text-[15px] font-semibold">
        Logs
      </h2>
      <div role="alert" className="flex flex-wrap items-center gap-3 border-t p-4 text-sm">
        <span>Something went wrong in the live log view.</span>
        <Button size="sm" variant="outline" onClick={() => window.location.reload()}>
          Reload
        </Button>
      </div>
    </Card>
  );
}

/**
 * The live log panel, the same on every page: collapsible, with a minimum
 * level, a source and a device-or-text filter kept in the URL, pause and
 * resume, and the virtualised tail of lines. With device, one drone's lines
 * only (its page). Inline it is a card in the page; docked (the desktop
 * dashboard) it sits fixed to the bottom of the viewport, see
 * LogsPanelVariant. If it fails to render, it shows a panel to reload the
 * page rather than take the page down.
 */
export const LogsPanel = memo(function LogsPanel(props: LogsPanelProps) {
  return (
    <ErrorBoundary fallback={<LogsPanelFailed />}>
      <LogsView {...props} />
    </ErrorBoundary>
  );
});

/**
 * "Last 5 min: 1 critical · 9 warn · 2 info": the lines of the last
 * windowMs by level, for the collapsed bar.
 */
export function summarize(lines: LogBuffer<LogItem>, now: number, windowMs: number = LOG_SUMMARY_WINDOW_MS): string {
  const counts: Record<LogEntry["level"], number> = { CRITICAL: 0, ERROR: 0, WARN: 0, INFO: 0, DEBUG: 0, UNKNOWN: 0 };
  const since = now - windowMs;
  for (let i = 0; i < lines.size; i++) {
    const item = lines.at(i) as LogItem;
    if (isLine(item) && Date.parse(item.timestamp) >= since) counts[item.level]++;
  }
  const parts = (
    [
      ["critical", counts.CRITICAL],
      ["error", counts.ERROR],
      ["warn", counts.WARN],
      ["info", counts.INFO],
      ["debug", counts.DEBUG + counts.UNKNOWN],
    ] as const
  )
    .filter(([, n]) => n > 0)
    .map(([word, n]) => `${n.toLocaleString("en-US")} ${word}`);
  return `Last ${Math.round(windowMs / 60_000)} min: ${parts.length > 0 ? parts.join(" · ") : "no lines"}`;
}

/** The element's rendered height, followed as it changes (0 before layout, and where nothing is laid out). */
function useMeasuredHeight(ref: RefObject<HTMLElement | null>): number {
  const [height, setHeight] = useState(0);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const measure = () => setHeight(el.offsetHeight);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, [ref]);
  return height;
}

/**
 * Level, source and a device filter that names a drone filter on the
 * server: changing one resubscribes, clears the view and backfills the
 * latest stored lines over REST. Other filter text keeps the lines in the
 * browser whose device or message contains it. Until droneIds is known, any
 * text shaped like a drone ID goes to the server, so a shared link loads at
 * once; once the drones are known, only theirs do. The subscription pauses
 * while the tab is hidden; coming back reloads the same way. A reconnect
 * reloads with a divider saying lines may be missing; a gap in seq adds
 * such a divider in place. Scrolling up, or selecting a line to read,
 * pauses the view; the pill that counts the new lines resumes it. Docked, the panel is fixed to the
 * bottom of the viewport, and leaves a spacer its own height in the page
 * flow, so the page scrolls above it and nothing hides behind it.
 */
function LogsView({ variant = "inline", device: locked, defaultLevel, defaultCollapsed = false, droneIds }: LogsPanelProps) {
  const docked = variant === "docked";
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const startLevel = defaultLevel ?? viewDefaultLevel(locked !== undefined);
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
  const match = useMemo(
    () => (needle ? (line: LogEntry) => line.drone_id.toLowerCase().includes(needle) || line.message.toLowerCase().includes(needle) : undefined),
    [needle],
  );

  const [feed] = useState(() => new LogFeed());
  useBufferVersion(feed);
  const tail = useRef<LogTailHandle>(null);
  const visible = useDocumentVisible();
  const [resyncs, setResyncs] = useState(0);
  // Inline, the panel starts as asked; docked, as the browser remembered it.
  const [inlineOpen, setInlineOpen] = useState(!defaultCollapsed);
  const [dockOpen, setDockOpen] = useDockOpen();
  const open = docked ? dockOpen : inlineOpen;
  const setOpen = docked ? setDockOpen : setInlineOpen;
  const panel = useRef<HTMLDivElement>(null);
  const dockHeight = useMeasuredHeight(panel);
  // Docked, the panel covers the bottom of the viewport, so anything
  // scrolled into view (a focused row, a clicked link) must land above it:
  // the page's scroll padding follows the dock's height. (The top padding,
  // for the sticky header, is in globals.css.)
  useEffect(() => {
    if (!docked) return;
    document.documentElement.style.scrollPaddingBottom = `${dockHeight}px`;
    return () => {
      document.documentElement.style.scrollPaddingBottom = "";
    };
  }, [docked, dockHeight]);
  const desktop = useIsDesktop();
  const now = useNow();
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
  // to the tab. The subscription (LogStream, a child) is made first, so its
  // lines wait for the backfill rather than miss it.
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

  const resume = () => {
    feed.resume();
    tail.current?.jumpToLatest();
  };
  const newLines = feed.newWhilePaused;
  const levelId = useId();
  const sourceId = useId();
  const options = useId();

  return (
    <>
      {/* Docked, the panel is out of the flow: this holds its place, so the page scrolls above it. */}
      {docked && <div aria-hidden="true" data-slot="logs-dock-spacer" style={{ height: dockHeight }} />}
      <Collapsible open={open} onOpenChange={setOpen} asChild>
        <Card
          ref={panel}
          role="region"
          aria-labelledby="logs-heading"
          data-slot="logs-panel"
          data-variant={variant}
          className={cn("relative gap-0 overflow-hidden py-0", docked && "fixed inset-x-0 bottom-0 z-30 rounded-none border-x-0 border-b-0 shadow-[0_-6px_20px_rgba(0,0,0,0.08)]")}
        >
          <div className="flex min-h-[52px] flex-wrap items-center gap-x-3 gap-y-2 py-2.5 pr-4 pl-2">
            <h2 id="logs-heading" className="text-[15px] font-semibold">
              <CollapsibleTrigger asChild>
                <button type="button" className="inline-flex h-8 items-center gap-1.5 rounded-md px-2 hover:bg-accent focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none">
                  {/* Inline the chevron points right when closed and down when open; docked, up (the list opens above the bar) and down. */}
                  <ChevronRight aria-hidden="true" className={cn("size-4 text-muted-foreground transition-transform", open ? "rotate-90" : docked && "-rotate-90")} />
                  Logs
                </button>
              </CollapsibleTrigger>
            </h2>
            {feed.paused ? (
              <Badge variant="outline" className="rounded-md border-status-warning/40 bg-status-warning/10 text-status-warning">
                Paused
              </Badge>
            ) : (
              <Badge variant="outline" className="gap-1.5 rounded-md border-status-nominal/40 bg-status-nominal/10 text-status-nominal">
                <span aria-hidden="true" className="size-[7px] rounded-full bg-current" />
                Streaming
              </Badge>
            )}
            {open ? (
              <>
                <span className="flex-1" />
                <span className="inline-flex items-center gap-2">
                  <span id={levelId} className="text-xs text-muted-foreground">
                    Level
                  </span>
                  <ToggleGroup type="single" variant="outline" size="sm" aria-labelledby={levelId} value={filters.level} onValueChange={(v) => v && update({ level: v as MinLevel })}>
                    {minLevels.map(({ level, label }) => (
                      <ToggleGroupItem key={level} value={level} className="text-[13px] data-[state=on]:bg-foreground data-[state=on]:text-background">
                        {label}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                </span>
                <span className="inline-flex items-center gap-2">
                  <span id={sourceId} className="text-xs text-muted-foreground">
                    Source
                  </span>
                  <ToggleGroup type="single" variant="outline" size="sm" aria-labelledby={sourceId} value={filters.source} onValueChange={(v) => v && update({ source: v as SourceFilter })}>
                    {sources.map(({ source, label }) => (
                      <ToggleGroupItem key={source} value={source} className="text-[13px] data-[state=on]:bg-foreground data-[state=on]:text-background">
                        {label}
                      </ToggleGroupItem>
                    ))}
                  </ToggleGroup>
                </span>
                <div className="relative w-full sm:w-44">
                  <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                  {/* Locked to a drone, the filter only shows it: read-only, muted, out of the tab order. */}
                  <Input
                    type={locked === undefined ? "search" : "text"}
                    aria-label="Filter by device or text"
                    placeholder="Device or text"
                    list={locked === undefined ? options : undefined}
                    readOnly={locked !== undefined}
                    aria-readonly={locked !== undefined || undefined}
                    tabIndex={locked === undefined ? undefined : -1}
                    value={locked ?? text}
                    onChange={(e) => type(e.target.value)}
                    className={cn("h-8 pl-8 text-[13px] md:text-[13px]", locked !== undefined && "cursor-default bg-muted font-mono text-muted-foreground focus-visible:ring-0")}
                  />
                  {locked === undefined && (
                    <datalist id={options}>
                      {droneIds?.map((id) => (
                        <option key={id} value={id} />
                      ))}
                    </datalist>
                  )}
                </div>
                {feed.paused ? (
                  <Button size="sm" variant="outline" onClick={resume}>
                    <Play aria-hidden="true" />
                    Resume
                  </Button>
                ) : (
                  <Button size="sm" variant="outline" onClick={() => feed.pause()}>
                    <Pause aria-hidden="true" />
                    Pause
                  </Button>
                )}
              </>
            ) : (
              <>
                <span className="flex-1 text-[13px] text-muted-foreground tabular-nums">{summarize(feed.lines, now)}</span>
                <CollapsibleTrigger asChild>
                  <Button size="sm" variant="outline">
                    {docked ? "Open logs" : "Expand"}
                  </Button>
                </CollapsibleTrigger>
              </>
            )}
          </div>
          {visible && <LogStream filter={filter} feed={feed} onResync={onResync} />}
          <CollapsibleContent>
            <div className="border-t">
              {feed.loading && <p className="border-b px-4 py-1.5 text-xs text-muted-foreground">Loading earlier lines…</p>}
              {feed.backfillFailed && <p className="border-b px-4 py-1.5 text-xs text-muted-foreground">Could not load earlier lines; showing live lines only.</p>}
              {/* Not a live region: it changes every second. */}
              {feed.rate && (
                <p className="border-b px-4 py-1.5 text-xs text-muted-foreground tabular-nums">
                  Live rate ~{feed.rate.total.toLocaleString("en-US")} lines/s, showing {feed.rate.shown.toLocaleString("en-US")}/s; narrow the filter to see every line
                </p>
              )}
              <LogTail
                key={feed.generation}
                ref={tail}
                buffer={feed.lines}
                match={match}
                rowHeight={desktop ? LOG_ROW_HEIGHT : LOG_ROW_HEIGHT_NARROW}
                narrow={!desktop}
                onScrollAway={() => feed.pause()}
              />
            </div>
            {feed.paused && (
              <Button size="sm" onClick={resume} className="absolute bottom-3.5 left-1/2 -translate-x-1/2 rounded-full shadow-md">
                <ArrowDown aria-hidden="true" />
                {newLines.toLocaleString("en-US")} new {newLines === 1 ? "line" : "lines"}
              </Button>
            )}
          </CollapsibleContent>
        </Card>
      </Collapsible>
    </>
  );
}
