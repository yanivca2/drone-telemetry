"use client";

import { useVirtualizer } from "@tanstack/react-virtual";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useRef, useState } from "react";

import { StatusPill } from "@/components/common/StatusPill";
import type { DroneState } from "@/lib/api";
import { ago } from "@/lib/time";
import { cn } from "@/lib/utils";

/** A row's height in pixels; rows are fixed-height so the list is cheap to virtualise. */
export const ROW_HEIGHT = 44;

/** The current time, updated every second, for "last seen" labels. */
function useNow(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);
  return now;
}

// Phone: drone, status, battery. Wider: every column.
const grid = "grid grid-cols-[minmax(6rem,1fr)_7rem_minmax(6rem,1fr)] sm:grid-cols-[minmax(7rem,1fr)_7rem_minmax(8rem,1.5fr)_6rem_5rem_7rem] items-center gap-3 px-3";
const wide = "hidden sm:block";

function BatteryBar({ pct }: { pct: number | undefined }) {
  if (pct === undefined) return <span className="text-muted-foreground">—</span>;
  const low = pct < 20;
  return (
    <div className="flex items-center gap-2">
      <div
        role="meter"
        aria-label="Battery"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={Math.round(pct)}
        className="h-2 w-full max-w-24 overflow-hidden rounded-full bg-muted"
      >
        <div className={cn("h-full rounded-full", low ? "bg-status-critical" : "bg-status-nominal")} style={{ width: `${Math.max(0, Math.min(100, pct))}%` }} />
      </div>
      <span className="w-10 text-right tabular-nums">{Math.round(pct)}%</span>
    </div>
  );
}

/**
 * The drone list: one row per drone, virtualised, so only the rows on screen
 * are in the DOM however many drones there are. A row opens the drone's
 * Inspector.
 */
export function DroneTable({ drones }: { drones: readonly DroneState[] }) {
  const router = useRouter();
  const scroller = useRef<HTMLDivElement>(null);
  const now = useNow();
  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Virtual returns functions React Compiler cannot memoise; this component is not compiled
  const rows = useVirtualizer({
    count: drones.length,
    getScrollElement: () => scroller.current,
    estimateSize: () => ROW_HEIGHT,
    overscan: 8,
  });

  return (
    <div role="table" aria-label="Drones" aria-rowcount={drones.length + 1} className="rounded-lg border bg-card text-card-foreground">
      <div role="rowgroup">
        <div role="row" aria-rowindex={1} className={cn(grid, "h-10 border-b text-xs font-medium text-muted-foreground")}>
          <span role="columnheader">Drone</span>
          <span role="columnheader">Status</span>
          <span role="columnheader">Battery</span>
          <span role="columnheader" className={wide}>
            Motor temp
          </span>
          <span role="columnheader" className={wide}>
            Alerts
          </span>
          <span role="columnheader" className={wide}>
            Last seen
          </span>
        </div>
      </div>
      {drones.length === 0 ? (
        <p className="p-6 text-center text-sm text-muted-foreground">No drones match.</p>
      ) : (
        <div ref={scroller} role="rowgroup" className="h-[min(60vh,40rem)] overflow-auto" tabIndex={0} aria-label="Drone rows, scrollable">
          <div className="relative w-full" style={{ height: rows.getTotalSize() }}>
            {rows.getVirtualItems().map((item) => {
              const d = drones[item.index];
              return (
                <div
                  key={d.drone_id}
                  role="row"
                  aria-rowindex={item.index + 2}
                  onClick={() => router.push(`/drones/${encodeURIComponent(d.drone_id)}`)}
                  className={cn(grid, "absolute top-0 left-0 w-full cursor-pointer border-b text-sm hover:bg-accent/50")}
                  style={{ height: ROW_HEIGHT, transform: `translateY(${item.start}px)` }}
                >
                  <span role="cell" className="font-mono">
                    <Link href={`/drones/${encodeURIComponent(d.drone_id)}`} className="rounded underline-offset-4 hover:underline focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none" onClick={(e) => e.stopPropagation()}>
                      {d.drone_id}
                    </Link>
                  </span>
                  <span role="cell">
                    <StatusPill status={d.status} />
                  </span>
                  <span role="cell">
                    <BatteryBar pct={d.battery_pct} />
                  </span>
                  <span role="cell" className={cn(wide, "tabular-nums")}>
                    {d.motor_temp_c === undefined ? "—" : `${d.motor_temp_c.toFixed(1)} °C`}
                  </span>
                  <span
                    role="cell"
                    className={cn(
                      wide,
                      "tabular-nums",
                      d.open_alerts > 0 && "font-semibold",
                      d.worst_severity === "CRITICAL" && "text-status-critical",
                      d.worst_severity === "WARN" && "text-status-warning",
                    )}
                  >
                    {d.open_alerts}
                    {d.worst_severity && <span className="sr-only">{d.worst_severity === "CRITICAL" ? ", critical" : ", warning"}</span>}
                  </span>
                  <span role="cell" className={cn(wide, "text-muted-foreground")}>
                    {ago(d.last_seen_at, now)}
                  </span>
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}
