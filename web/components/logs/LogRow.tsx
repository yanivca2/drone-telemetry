"use client";

import Link from "next/link";
import { memo } from "react";

import type { LogEntry } from "@/lib/live";
import { cn } from "@/lib/utils";

/** A row's height in pixels on a desktop, where a line fits one row; rows are fixed-height so the list is cheap to virtualise. */
export const LOG_ROW_HEIGHT = 24;
/** A row's height on a phone, where the message wraps under the time, device, source and level. */
export const LOG_ROW_HEIGHT_NARROW = 44;

/** Each level's look: DEBUG muted, INFO plain, WARN amber, ERROR red text, CRITICAL a red row with a left accent. */
const levelView: Record<LogEntry["level"], { row?: string; meta: string; level: string; message: string }> = {
  UNKNOWN: { meta: "text-muted-foreground", level: "text-muted-foreground", message: "text-muted-foreground" },
  DEBUG: { meta: "text-muted-foreground", level: "text-muted-foreground", message: "text-muted-foreground" },
  INFO: { meta: "text-muted-foreground", level: "text-muted-foreground", message: "text-foreground/80" },
  WARN: { meta: "text-muted-foreground", level: "text-status-warning", message: "text-foreground" },
  ERROR: { meta: "text-muted-foreground", level: "text-status-critical font-semibold", message: "text-status-critical" },
  CRITICAL: {
    row: "bg-status-critical/10 shadow-[inset_3px_0_0_var(--status-critical)]",
    meta: "text-status-critical/80",
    level: "text-status-critical font-semibold",
    message: "text-status-critical font-medium",
  },
};

/** HH:MM:SS.mmm from the server's RFC 3339 UTC timestamp. */
export function clock(timestamp: string): string {
  return timestamp.slice(11, 23);
}

/**
 * One log line on one row: time, device (a link to the drone's page), source,
 * level and message. The message is a button that shows every field of the
 * line beside the list. On a phone (narrow) the message wraps under the
 * rest. Memoised by the line it shows, so a new frame re-renders only rows
 * that changed.
 */
export const LogRow = memo(function LogRow({ line, selected, onSelect, narrow = false }: { line: LogEntry; selected: boolean; onSelect: (line: LogEntry) => void; narrow?: boolean }) {
  const v = levelView[line.level];
  return (
    <div
      data-level={line.level}
      className={cn("flex h-full w-full items-center gap-x-3 px-3 hover:bg-accent/50", narrow ? "flex-wrap content-center gap-y-0.5 py-1" : "flex-nowrap", v.row, selected && "bg-accent")}
    >
      <span className={cn("w-[5.5rem] shrink-0", v.meta)}>{clock(line.timestamp)}</span>
      <Link
        href={`/drones/${encodeURIComponent(line.drone_id)}`}
        className={cn("w-[4.5rem] shrink-0 truncate rounded font-medium underline-offset-4 hover:underline focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none", line.level === "CRITICAL" && "text-status-critical")}
      >
        {line.drone_id}
      </Link>
      <span className={cn("w-12 shrink-0", v.meta)}>{line.source}</span>
      <span className={cn("w-14 shrink-0", v.level)}>{line.level}</span>
      {line.late && (
        <span title="Older than the server's stale limit when it arrived" className="shrink-0 rounded border border-status-warning/60 px-1 text-[10px] leading-4 text-status-warning uppercase">
          late
        </span>
      )}
      <button
        type="button"
        aria-pressed={selected}
        onClick={() => onSelect(line)}
        className={cn(
          "min-w-0 flex-1 truncate rounded text-left focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none focus-visible:ring-inset",
          narrow && "basis-full",
          v.message,
        )}
      >
        {line.message}
      </button>
    </div>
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
