"use client";

import type { FleetSummary } from "@/lib/api";
import { cn } from "@/lib/utils";

const tiles = [
  { key: "total", label: "Total", className: "" },
  { key: "online", label: "Online", className: "text-status-nominal" },
  { key: "offline", label: "Offline", className: "text-status-offline" },
  { key: "active_alerts", label: "Active alerts", className: "text-status-critical" },
] as const;

/** The fleet's counts: one row on wide screens, a 2 × 2 grid on phones. */
export function SummaryTiles({ summary }: { summary: FleetSummary | undefined }) {
  return (
    <section aria-label="Fleet summary">
      <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {tiles.map(({ key, label, className }) => (
          <div key={key} className="rounded-lg border bg-card p-4 text-card-foreground">
            <dt className="text-sm text-muted-foreground">{label}</dt>
            <dd className={cn("text-3xl font-semibold tabular-nums", summary && summary[key] > 0 && className)}>
              {summary ? summary[key].toLocaleString("en-US") : "—"}
            </dd>
          </div>
        ))}
      </dl>
    </section>
  );
}
