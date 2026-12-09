"use client";

import { X } from "lucide-react";
import { useEffect, useRef } from "react";

import { Button } from "@/components/ui/button";
import type { LogEntry } from "@/lib/live";

/**
 * Every field of one log line, beside the list (below it on narrow screens).
 * Opening it moves focus to it, so a keyboard or screen reader user lands on
 * it; Escape closes it.
 */
export function LogDetails({ line, onClose }: { line: LogEntry; onClose: () => void }) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    heading.current?.focus();
  }, [line.id]);
  const fields: [string, string][] = [
    ["Time", line.timestamp],
    ["Drone", line.drone_id],
    ["Boot ID", line.boot_id],
    ["Sequence", String(line.seq)],
    ["Source", line.source],
    ["Level", line.level],
    ["Error code", String(line.error_code)],
    ["Flow ID", String(line.flow_id)],
    ["Firmware", line.firmware_ver ?? "—"],
    ["Location", line.location ? `${line.location.lat.toFixed(5)}, ${line.location.lon.toFixed(5)}` : "—"],
    ["Late", line.late ? "Yes, older than the server's stale limit on arrival" : "No"],
  ];
  return (
    <aside
      aria-labelledby="log-details-heading"
      onKeyDown={(e) => {
        if (e.key === "Escape") onClose();
      }}
      className="flex flex-col gap-3 rounded-lg border bg-card p-4 text-card-foreground">
      <div className="flex items-center justify-between gap-2">
        <h3 id="log-details-heading" ref={heading} tabIndex={-1} className="text-sm font-semibold focus-visible:outline-none">
          Log line
        </h3>
        <Button size="icon-sm" variant="ghost" aria-label="Close details" onClick={onClose}>
          <X aria-hidden="true" />
        </Button>
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs">
        {fields.map(([term, value]) => (
          <div key={term} className="contents">
            <dt className="text-muted-foreground">{term}</dt>
            <dd className="font-mono break-all">{value}</dd>
          </div>
        ))}
      </dl>
      <p className="font-mono text-xs break-words whitespace-pre-wrap">{line.message}</p>
    </aside>
  );
}
