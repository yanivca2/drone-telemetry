"use client";

import { useMemo } from "react";

import { KpiFilterCard } from "@/components/common/KpiFilterCard";
import { Progress } from "@/components/ui/progress";
import type { AlertRule, DroneState, FleetSummary } from "@/lib/api";
import { ALERT_AGE_WARN_MS } from "@/lib/config";
import { DEFAULT_LOW_BATTERY_PCT, type FleetFilters, isLowBattery } from "@/lib/fleetFilters";
import { thresholdsFor } from "@/lib/thresholds";
import { type FeedAlert, countOpen } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";

const n = (x: number) => x.toLocaleString("en-US");

/**
 * The fleet's counts as four cards that filter the drone table: Online,
 * Offline, Open alerts and Low battery. Until the counts load the cards
 * pulse; if they could not be loaded, they show a dash (the dashboard says
 * why above them). The open-alert count, its breakdown and the
 * unacknowledged count come from the alert feed, as the alert panel's
 * count does, so the two agree (the summary's count, which the fleet
 * stream refreshes only once a second, stands in until the feed loads);
 * the low-battery count comes from the drones themselves. Both wait for
 * their data.
 */
export function SummaryTiles({
  summary,
  failed = false,
  drones,
  alerts,
  rules,
  filters,
  onFilter,
  ageWarnMs = ALERT_AGE_WARN_MS,
}: {
  summary: FleetSummary | undefined;
  failed?: boolean;
  drones: Iterable<DroneState> | undefined;
  /** The alert feed's alerts; undefined while they load. */
  alerts: readonly FeedAlert[] | undefined;
  rules: AlertRule[] | undefined;
  filters: FleetFilters;
  /** Replaces the filters the cards own (status, has alert, low battery); the ID text stays. */
  onFilter: (change: Partial<FleetFilters>) => void;
  ageWarnMs?: number;
}) {
  const now = useNow();
  const lowPct = thresholdsFor(rules, "battery_pct").warning?.value ?? DEFAULT_LOW_BATTERY_PCT;
  const low = useMemo(() => {
    if (!drones) return undefined;
    let count = 0;
    for (const d of drones) if (isLowBattery(d, lowPct)) count++;
    return count;
  }, [drones, lowPct]);
  const open = countOpen(alerts);
  const openCount = open?.open ?? summary?.open_alerts;
  const late = alerts?.filter((a) => a.status === "ACTIVE" && now - Date.parse(a.opened_at) > ageWarnMs).length ?? 0;
  const minutes = Math.round(ageWarnMs / 60_000);

  const onlyStatus = (s: DroneState["status"]) => filters.status.size === 1 && filters.status.has(s);
  const toggleStatus = (s: DroneState["status"]) => onFilter({ status: onlyStatus(s) ? new Set() : new Set([s]) });
  const loading = !summary && !failed;
  const count = (key: "online" | "offline") => (summary ? n(summary[key]) : undefined);

  return (
    <section aria-label="Fleet summary" className="grid grid-cols-2 gap-2.5 sm:gap-3 lg:grid-cols-4">
      <KpiFilterCard
        label="Online"
        value={count("online")}
        tone={summary && summary.online > 0 ? "nominal" : undefined}
        aside={summary && `/ ${n(summary.total)}`}
        footer={
          summary &&
          summary.total > 0 && (
            <Progress
              value={Math.round((100 * summary.online) / summary.total)}
              aria-valuenow={Math.round((100 * summary.online) / summary.total)}
              aria-label="Share of the fleet online"
              className="hidden h-1 bg-muted sm:block [&>[data-slot=progress-indicator]]:bg-status-nominal"
            />
          )
        }
        pressed={onlyStatus("ONLINE")}
        onClick={() => toggleStatus("ONLINE")}
        loading={loading}
      />
      <KpiFilterCard label="Offline" value={count("offline")} pressed={onlyStatus("OFFLINE")} onClick={() => toggleStatus("OFFLINE")} loading={loading} />
      <KpiFilterCard
        label="Open alerts"
        value={openCount === undefined ? undefined : n(openCount)}
        tone={openCount ? "critical" : undefined}
        aside={open && open.open > 0 && <span className="hidden sm:inline">{`${n(open.critical)} critical · ${n(open.warning)} warning`}</span>}
        footer={late > 0 && <span className="text-xs text-status-critical tabular-nums">{`${n(late)} unacknowledged > ${minutes} min`}</span>}
        pressed={filters.hasAlert}
        onClick={() => onFilter({ hasAlert: !filters.hasAlert })}
        loading={loading && !open}
      />
      <KpiFilterCard
        label={`Low battery (< ${lowPct} %)`}
        value={low === undefined ? undefined : n(low)}
        tone={low ? "warning" : undefined}
        pressed={filters.lowBattery}
        onClick={() => onFilter({ lowBattery: !filters.lowBattery })}
        loading={drones === undefined && !failed}
      />
    </section>
  );
}
