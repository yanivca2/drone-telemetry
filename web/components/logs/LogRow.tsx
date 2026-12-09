"use client";

import { memo } from "react";

import type { LogEntry } from "@/lib/live";
import { cn } from "@/lib/utils";

/** A row's height in pixels; rows are fixed-height so the list is cheap to virtualise. */
export const LOG_ROW_HEIGHT = 24;

export const levelColors: Record<LogEntry["level"], string> = {
  UNKNOWN: "text-muted-foreground",
  DEBUG: "text-muted-foreground",
  INFO: "text-sky-700 dark:text-sky-400",
  WARN: "text-status-warning",
  ERROR: "text-status-critical",
  CRITICAL: "text-status-critical font-semibold",
};

/** HH:MM:SS.mmm from the server's RFC 3339 UTC timestamp. */
export function clock(timestamp: string): string {
  return timestamp.slice(11, 23);
}

/**
 * One log line on one row: time, drone, source, level and message. Memoised
 * by the line it shows, so a new frame re-renders only rows that changed.
 */
export const LogRow = memo(function LogRow({ line, selected, onSelect }: { line: LogEntry; selected: boolean; onSelect: (line: LogEntry) => void }) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      onClick={() => onSelect(line)}
      className={cn(
        "flex h-full w-full items-center gap-3 px-3 text-left whitespace-nowrap hover:bg-accent/50 focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none focus-visible:ring-inset",
        selected && "bg-accent",
      )}
    >
      <span className="text-muted-foreground">{clock(line.timestamp)}</span>
      <span>{line.drone_id}</span>
      <span className="w-12 text-muted-foreground">{line.source}</span>
      <span className={cn("w-16", levelColors[line.level])}>{line.level}</span>
      {line.late && (
        <span title="Older than the server's stale limit when it arrived" className="rounded border border-status-warning/60 px-1 text-[10px] leading-4 text-status-warning uppercase">
          late
        </span>
      )}
      <span className="truncate">{line.message}</span>
    </button>
  );
});

/** A divider row with text in the middle. */
function Divider({ text, className }: { text: string; className?: string }) {
  return (
    <div className={cn("flex h-full items-center gap-3 px-3 text-muted-foreground", className)} role="separator" aria-label={text}>
      <span aria-hidden="true" className="h-px flex-1 bg-border" />
      <span className="truncate">{text}</span>
      <span aria-hidden="true" className="h-px flex-1 bg-border" />
    </div>
  );
}

/** A divider where the server dropped lines of this view (or a pause outgrew its buffer). */
export function SkippedRow({ count }: { count: number }) {
  return <Divider text={`${count.toLocaleString("en-US")} lines skipped`} />;
}

/** A divider where lines may be missing that nobody counted (a reconnect, a gap in seq). */
export function NoticeRow({ text }: { text: string }) {
  return <Divider text={text} className="text-status-warning" />;
}
