"use client";

import { useVirtualizer } from "@tanstack/react-virtual";
import { useCallback, useLayoutEffect, useRef, useState } from "react";

import type { LogEntry } from "@/lib/live";
import type { LogBuffer } from "@/lib/logBuffer";
import { useBufferVersion } from "@/lib/useBufferVersion";
import { cn } from "@/lib/utils";

import { LogDetails } from "./LogDetails";
import { LOG_ROW_HEIGHT, LogRow } from "./LogRow";

/**
 * The lines of a log buffer, oldest at the top: virtualised, so only the
 * rows on screen are in the DOM, and rendered at most once per animation
 * frame. At the bottom it follows new lines. Scrolled up, or with focus on a
 * row, it holds still: as the full ring drops its oldest lines, it scrolls
 * back by as many rows so the same lines stay on screen. A click on a row
 * shows all its fields in a side panel.
 */
export function LogTail({ buffer }: { buffer: LogBuffer<LogEntry> }) {
  const version = useBufferVersion(buffer);
  const scroller = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const evicted = useRef(buffer.evicted);
  const [selected, setSelected] = useState<LogEntry | null>(null);
  const size = buffer.size;
  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Virtual returns functions React Compiler cannot memoise; this component is not compiled
  const rows = useVirtualizer({
    count: size,
    getScrollElement: () => scroller.current,
    estimateSize: () => LOG_ROW_HEIGHT,
    overscan: 10,
  });

  // After each frame's render, before the browser paints: follow the tail,
  // or keep the lines on screen where they were.
  useLayoutEffect(() => {
    const dropped = buffer.evicted - evicted.current;
    evicted.current = buffer.evicted;
    const el = scroller.current;
    if (!el) return;
    // A focused row must not scroll away (its focus would fall to the page).
    const rowFocused = document.activeElement !== el && el.contains(document.activeElement);
    if (atBottom.current && !rowFocused) el.scrollTop = el.scrollHeight;
    else if (dropped > 0) el.scrollTop -= dropped * LOG_ROW_HEIGHT;
  }, [buffer, version]);

  const onScroll = () => {
    const el = scroller.current as HTMLDivElement;
    atBottom.current = el.scrollTop + el.clientHeight >= el.scrollHeight - LOG_ROW_HEIGHT;
  };
  const select = useCallback((line: LogEntry) => setSelected((cur) => (cur?.id === line.id ? null : line)), []);
  const close = () => {
    setSelected(null);
    scroller.current?.focus();
  };

  return (
    <div className={cn("grid gap-3", selected && "lg:grid-cols-[minmax(0,1fr)_20rem]")}>
      {size === 0 ? (
        <p className="rounded-lg border p-6 text-center text-sm text-muted-foreground">Waiting for log lines…</p>
      ) : (
        <div
          ref={scroller}
          onScroll={onScroll}
          role="region"
          aria-label="Log lines, scrollable"
          tabIndex={0}
          className="h-[min(50vh,32rem)] overflow-auto rounded-lg border bg-card font-mono text-xs text-card-foreground"
        >
          <ol aria-label="Log lines" className="relative w-full" style={{ height: rows.getTotalSize() }}>
            {rows.getVirtualItems().map((item) => {
              const line = buffer.at(item.index) as LogEntry;
              return (
                <li
                  key={line.id}
                  aria-setsize={size}
                  aria-posinset={item.index + 1}
                  className="absolute top-0 left-0 w-full"
                  style={{ height: LOG_ROW_HEIGHT, transform: `translateY(${item.start}px)` }}
                >
                  <LogRow line={line} selected={selected?.id === line.id} onSelect={select} />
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
