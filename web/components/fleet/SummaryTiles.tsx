"use client";

import { Skeleton } from "@/components/ui/skeleton";
import type { FleetSummary } from "@/lib/api";
import { cn } from "@/lib/utils";

const tiles = [
  { key: "total", label: "Total", className: "" },
  { key: "online", label: "Online", className: "text-status-nominal" },
  { key: "offline", label: "Offline", className: "text-status-offline" },
  { key: "open_alerts", label: "Open alerts", className: "text-status-critical" },
] as const;

/**
 * The fleet's counts: one row on wide screens, a 2 × 2 grid on phones. The
 * open alerts tile also says how many of them nobody has acknowledged yet.
 * Until the counts load the tiles pulse; if they could not be loaded, they
 * show a dash (the dashboard says why above them).
 */
export function SummaryTiles({ summary, failed = false }: { summary: FleetSummary | undefined; failed?: boolean }) {
  return (
    <section aria-label="Fleet summary">
      <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {tiles.map(({ key, label, className }) => (
          <div key={key} className="rounded-lg border bg-card p-4 text-card-foreground">
            <dt className="text-sm text-muted-foreground">{label}</dt>
            {summary ? (
              <dd className={cn("text-3xl font-semibold tabular-nums", summary[key] > 0 && className)}>{summary[key].toLocaleString("en-US")}</dd>
            ) : failed ? (
              <dd className="text-3xl font-semibold text-muted-foreground">—</dd>
            ) : (
              <dd aria-busy="true">
                <span className="sr-only">Loading</span>
                <Skeleton className="mt-1 h-8 w-20" />
              </dd>
            )}
            {key === "open_alerts" && summary && (
              <dd className="text-sm text-muted-foreground tabular-nums">
                {summary.unacknowledged_alerts.toLocaleString("en-US")} unacknowledged
              </dd>
            )}
          </div>
        ))}
      </dl>
    </section>
  );
}
