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
      <span className="truncate">{line.message}</span>
    </button>
  );
});
