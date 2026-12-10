"use client";

import { ArrowDown, ArrowUp, ChevronRight, X } from "lucide-react";
import Link from "next/link";
import { useState } from "react";

import { AlertTypeBadge } from "@/components/common/AlertTypeBadge";
import { BatteryBar } from "@/components/common/BatteryBar";
import { StatusDot, presenceLabel } from "@/components/common/StatusDot";
import { ThresholdValue } from "@/components/common/ThresholdValue";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { TABLE_PAGE_SIZE } from "@/lib/config";
import { type Sort, sortDrones } from "@/lib/fleetFilters";
import { thresholdsFor } from "@/lib/thresholds";
import { agoShort } from "@/lib/time";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

import type { DroneTableProps } from "./DroneTable";
import { filterBadges } from "./DroneTable";

const n = (x: number) => x.toLocaleString("en-US");

/** The orders the Sort button cycles through on a phone. */
export const cardSorts: { sort: Sort; label: string }[] = [
  { sort: { key: "alert", dir: "desc" }, label: "Alerts" },
  { sort: { key: "temp", dir: "desc" }, label: "Temp" },
  { sort: { key: "battery", dir: "asc" }, label: "Battery" },
  { sort: { key: "drone", dir: "asc" }, label: "ID" },
];

/**
 * The drone table as a list of tappable cards, for phones: the active filter
 * as a chip, how many of the fleet are shown, a Sort button that cycles
 * through the orders, pageSize cards and "Load more". Each card has the
 * drone's ID and alert type, then its presence and age, battery and motor
 * temperature. Every tap target is at least 44 px tall.
 */
export function DroneCards({ drones, total, alertsByDrone, rules, filters, onFilter, pageSize = TABLE_PAGE_SIZE }: Omit<DroneTableProps, "idText" | "onIdText">) {
  const [sortIndex, setSortIndex] = useState(0);
  const [shown, setShown] = useState(pageSize);
  const { sort, label } = cardSorts[sortIndex];
  const sorted = sortDrones(drones, sort).slice(0, shown);
  const temp = thresholdsFor(rules, "motor_temp_c");
  const now = useNow();
  const badges = filterBadges(filters);
  return (
    <section aria-labelledby="drones-heading" className="flex flex-col gap-2.5">
      <div className="flex items-center gap-2">
        <h2 id="drones-heading" className="sr-only">
          Drones
        </h2>
        {badges.map((b) => (
          <Badge key={b.key} variant="secondary" className="h-8 gap-0.5 rounded-md pr-1">
            {b.label}
            <button
              type="button"
              aria-label={`Clear filter: ${b.label}`}
              onClick={() => onFilter({ [b.key]: b.key === "status" ? new Set() : false })}
              className="inline-flex size-6 items-center justify-center rounded text-muted-foreground"
            >
              <X aria-hidden="true" className="size-3.5" />
            </button>
          </Badge>
        ))}
        <span className="flex-1 text-[13px] text-muted-foreground tabular-nums">{total === undefined ? `${n(drones.length)} shown` : `${n(drones.length)} of ${n(total)}`}</span>
        <Button variant="outline" size="sm" className="h-9" onClick={() => setSortIndex((i) => (i + 1) % cardSorts.length)}>
          Sort: {label} {sort.dir === "desc" ? <ArrowDown aria-hidden="true" /> : <ArrowUp aria-hidden="true" />}
          <span className="sr-only">{sort.dir === "desc" ? "descending" : "ascending"}; change the order</span>
        </Button>
      </div>
      {drones.length === 0 ? (
        <p className="rounded-xl border p-6 text-center text-sm text-muted-foreground">No drones match.</p>
      ) : (
        <ul aria-label="Drones" className="overflow-hidden rounded-xl border bg-card text-card-foreground shadow-sm">
          {sorted.map((d) => {
            const offline = d.status !== "ONLINE";
            const worst = alertsByDrone?.get(d.drone_id)?.[0];
            return (
              <li key={d.drone_id} className="border-t first:border-t-0">
                <Link href={`/drones/${encodeURIComponent(d.drone_id)}`} className="flex min-h-14 flex-col justify-center gap-1.5 px-3.5 py-3 hover:bg-accent/50 focus-visible:bg-accent/50 focus-visible:outline-none">
                  <span className="flex items-center gap-2">
                    <span className="flex-1 font-mono text-sm font-medium">{d.drone_id}</span>
                    {d.open_alerts > 0 && (worst ? <AlertTypeBadge rule={worst.rule} severity={worst.severity} more={d.open_alerts - 1} /> : <AlertTypeBadge severity={d.worst_severity ?? "WARN"} />)}
                    <ChevronRight aria-hidden="true" className="size-4 text-muted-foreground" />
                  </span>
                  <span className="flex items-center gap-3 text-[13px] text-muted-foreground">
                    <span className="flex items-center gap-1.5">
                      <StatusDot status={d.status} className="size-[7px]" />
                      {presenceLabel[d.status]} · <span className={cn(offline && d.last_seen_at && "text-status-warning")}>{agoShort(d.last_seen_at, now)}</span>
                    </span>
                    {offline ? d.battery_pct !== undefined && <span>{Math.round(d.battery_pct)}% (last)</span> : <BatteryBar pct={d.battery_pct} value="percent" size="sm" />}
                    <ThresholdValue value={offline ? undefined : d.motor_temp_c} thresholds={temp} unit=" °C" />
                  </span>
                </Link>
              </li>
            );
          })}
          {drones.length > shown && (
            <li className="border-t">
              <Button variant="ghost" className="h-11 w-full rounded-none text-[13px] text-muted-foreground" onClick={() => setShown((s) => s + pageSize)}>
                Load more
              </Button>
            </li>
          )}
        </ul>
      )}
    </section>
  );
}
