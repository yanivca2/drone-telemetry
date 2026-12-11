"use client";

import { useVirtualizer } from "@tanstack/react-virtual";
import { type Ref, useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState } from "react";

import type { LogEntry } from "@/lib/live";
import type { LogBuffer } from "@/lib/logBuffer";
import { type LogItem, isLine, isSkipped } from "@/lib/logFeed";
import { useBufferVersion } from "@/lib/useBufferVersion";
import { cn } from "@/lib/utils";

import { LogDetails } from "./LogDetails";
import { LOG_ROW_HEIGHT, LogRow, NoticeRow, SkippedRow } from "./LogRow";

/** How tall the list is, inline or docked (pixels). */
export const LOG_TAIL_HEIGHT = 360;

/** What a parent can ask of the tail. */
export type LogTailHandle = {
  /** Scrolls to the newest line and follows again. */
  jumpToLatest: () => void;
};

/**
 * The items the tail lists: the whole buffer, or the ones a filter keeps.
 * During render and layout effects every index below count has an item; an
 * event handler may see a view the buffer has since outrun (a clear before
 * the next render), where at returns undefined.
 */
type View = { count: number; at: (index: number) => LogItem | undefined };

/** The first index in view whose item's ID is id or later (IDs grow oldest to newest). */
function lowerBound(view: View, id: number): number {
  let lo = 0;
  let hi = view.count;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if ((view.at(mid) as LogItem).id < id) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

/**
 * The items of a log buffer, oldest at the top: virtualised, so only the
 * rows on screen are in the DOM, and rendered at most once per animation
 * frame. match, if given, keeps only the lines it accepts (dividers always
 * show: skipped counts and notices). At the bottom it follows new lines.
 * Scrolled up, or with focus on a row, it holds still: it remembers the
 * item at the top of the view and keeps it there as lines arrive and old
 * ones drop out. Scrolling up away from the bottom calls onScrollAway, so
 * the panel can pause, and so does selecting a line: reading one is like
 * scrolling up. jumpToLatest (the handle) follows again. Rows are
 * rowHeight pixels tall; narrow rows wrap the message under the rest. A
 * click on a message shows all its fields in a side panel. The list is
 * height pixels tall and scrolls.
 */
export function LogTail({
  buffer,
  match,
  ref,
  rowHeight = LOG_ROW_HEIGHT,
  height = LOG_TAIL_HEIGHT,
  narrow = false,
  onScrollAway,
}: {
  buffer: LogBuffer<LogItem>;
  match?: (line: LogEntry) => boolean;
  ref?: Ref<LogTailHandle>;
  rowHeight?: number;
  height?: number;
  narrow?: boolean;
  onScrollAway?: () => void;
}) {
  useBufferVersion(buffer); // renders once a frame when the buffer changed
  // The view follows the buffer as it is now, not as of the last frame: the
  // virtualiser can render the tail in between (on a scroll), after a clear.
  const current = buffer.version;
  const scroller = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  /** The item at the top of the view, and how far it is scrolled past. */
  const anchor = useRef<{ id: number; offset: number } | null>(null);
  const [selected, setSelected] = useState<LogEntry | null>(null);
  // The latest onScrollAway, so select (given to every memoised row) keeps its identity.
  const scrollAway = useRef(onScrollAway);
  useEffect(() => {
    scrollAway.current = onScrollAway;
  }, [onScrollAway]);

  const view = useMemo<View>(() => {
    void current; // the buffer changed in place: rebuild the view
    if (!match) return { count: buffer.size, at: (i) => buffer.at(i) };
    const kept: LogItem[] = [];
    for (let i = 0; i < buffer.size; i++) {
      const item = buffer.at(i) as LogItem;
      if (!isLine(item) || match(item)) kept.push(item);
    }
    return { count: kept.length, at: (i) => kept[i] };
  }, [buffer, current, match]);

  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Virtual returns functions React Compiler cannot memoise; this component is not compiled
  const rows = useVirtualizer({
    count: view.count,
    getScrollElement: () => scroller.current,
    estimateSize: () => rowHeight,
    overscan: 10,
  });

  /** Records the item at the top of the view, for holding still. */
  const remember = (el: HTMLDivElement) => {
    const index = Math.min(Math.floor(el.scrollTop / rowHeight), view.count - 1);
    const item = view.at(index);
    anchor.current = item ? { id: item.id, offset: el.scrollTop - index * rowHeight } : null;
  };

  // After each render, before the browser paints: follow the tail, or put
  // the remembered item back at the top of the view.
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    // A focused row must not scroll away (its focus would fall to the page).
    const rowFocused = document.activeElement !== el && el.contains(document.activeElement);
    if (atBottom.current && !rowFocused) el.scrollTop = el.scrollHeight;
    else {
      // Set by the first layout effect, which follows: the tail starts at the bottom.
      const at = anchor.current as { id: number; offset: number };
      // Where the remembered item is now, or where it would be if it has
      // dropped out of the buffer or the filter.
      const index = lowerBound(view, at.id);
      el.scrollTop = index * rowHeight + (view.at(index)?.id === at.id ? at.offset : 0);
    }
    remember(el);
  });

  const onScroll = () => {
    const el = scroller.current as HTMLDivElement;
    const was = atBottom.current;
    atBottom.current = el.scrollTop + el.clientHeight >= el.scrollHeight - rowHeight;
    if (was && !atBottom.current) onScrollAway?.();
    remember(el);
  };
  const jumpToLatest = useCallback(() => {
    atBottom.current = true;
    const el = scroller.current;
    if (!el) return;
    // A focused row would hold the view still: move focus to the list itself.
    if (document.activeElement !== el && el.contains(document.activeElement)) el.focus();
    el.scrollTop = el.scrollHeight;
  }, []);
  useImperativeHandle(ref, () => ({ jumpToLatest }), [jumpToLatest]);

  /** Shows (or hides) a line's details. Reading a line is like scrolling up: the view stops following, and its owner may pause. */
  const select = useCallback((line: LogEntry) => {
    setSelected((cur) => (cur?.id === line.id ? null : line));
    if (!atBottom.current) return;
    atBottom.current = false;
    scrollAway.current?.();
  }, []);
  const close = () => {
    setSelected(null);
    scroller.current?.focus();
  };

  return (
    <div className={cn("grid", selected && "lg:grid-cols-[minmax(0,1fr)_20rem]")}>
      {view.count === 0 ? (
        <p style={{ height }} className="flex items-center justify-center p-6 text-center text-sm text-muted-foreground">
          {buffer.size === 0 ? "Waiting for log lines…" : "No lines match."}
        </p>
      ) : (
        <div
          ref={scroller}
          onScroll={onScroll}
          role="region"
          aria-label="Log lines, scrollable"
          tabIndex={0}
          style={{ height }}
          className="overflow-auto bg-card py-1.5 font-mono text-xs text-card-foreground"
        >
          <ol aria-label="Log lines" className="relative w-full" style={{ height: rows.getTotalSize() }}>
            {rows.getVirtualItems().map((row) => {
              const item = view.at(row.index) as LogItem;
              return (
                <li key={item.id} aria-setsize={view.count} aria-posinset={row.index + 1} className="absolute top-0 left-0 w-full" style={{ height: rowHeight, transform: `translateY(${row.start}px)` }}>
                  {isLine(item) ? (
                    <LogRow line={item} selected={selected?.id === item.id} onSelect={select} narrow={narrow} />
                  ) : isSkipped(item) ? (
                    <SkippedRow count={item.skipped} />
                  ) : (
                    <NoticeRow text={item.notice} />
                  )}
                </li>
              );
            })}
          </ol>
        </div>
      )}
      {selected && <LogDetails line={selected} onClose={close} />}
    </div>
  );
}
