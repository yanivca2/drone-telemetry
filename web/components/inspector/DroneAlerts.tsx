"use client";

import { memo } from "react";

import { SeverityBadge } from "@/components/common/SeverityBadge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import type { Alert, AlertRule } from "@/lib/api";
import { describeThreshold, metricUnits } from "@/lib/thresholds";
import { agoShort, clockUTC } from "@/lib/time";
import { type FeedAlert, alertTypeName, formatReading, ruleLabel } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

const n = (x: number) => x.toLocaleString("en-US");

/**
 * The drone page's alerts card: how many are open, and each one in a block
 * tinted by its severity, with its type, age, the reading now and at its
 * peak, since when it has breached the rule, and Acknowledge. A resolved
 * alert fades out.
 */
export function DroneAlerts({
  alerts,
  rules,
  error,
  onRetry,
  pending,
  onAcknowledge,
  announcements,
  fadeMs,
}: {
  /** This drone's alerts; undefined while they load. */
  alerts: FeedAlert[] | undefined;
  rules: AlertRule[] | undefined;
  error: Error | null;
  onRetry: () => void;
  pending: ReadonlySet<string>;
  onAcknowledge: (alert: Alert) => Promise<boolean>;
  announcements: { id: number; text: string }[];
  fadeMs: number;
}) {
  const open = alerts?.filter((a) => a.status !== "RESOLVED").length ?? 0;
  return (
    <section aria-labelledby="alerts-heading" className="overflow-hidden rounded-xl border bg-card text-card-foreground shadow-sm">
      <div className="flex items-center gap-2 px-4 py-3.5">
        <h2 id="alerts-heading" className="flex-1 text-[15px] font-semibold">
          Alerts
        </h2>
        <span className="text-[13px] text-muted-foreground tabular-nums">{alerts && `${n(open)} open`}</span>
      </div>
      <div role="log" aria-label="New alerts" aria-live="polite" aria-relevant="additions" className="sr-only">
        {announcements.map((a) => (
          <p key={a.id}>{a.text}</p>
        ))}
      </div>
      {error && alerts && (
        <p role="alert" className="flex items-center justify-between gap-2 border-t px-4 py-2 text-sm text-status-critical">
          Could not refresh the alerts
          <Button size="sm" variant="outline" onClick={onRetry}>
            Retry
          </Button>
        </p>
      )}
      {error && !alerts ? (
        <div role="alert" className="flex flex-col items-start gap-2 border-t p-4 text-sm text-status-critical">
          Could not load the alerts: {error.message}
          <Button size="sm" variant="outline" onClick={onRetry}>
            Retry
          </Button>
        </div>
      ) : !alerts ? (
        <div role="status" aria-busy="true" aria-label="Loading alerts" className="border-t p-4">
          <Skeleton className="h-20" />
        </div>
      ) : alerts.length === 0 ? (
        <p className="border-t p-6 text-center text-sm text-muted-foreground">No open alerts</p>
      ) : (
        <ul aria-label="Open alerts">
          {alerts.map((a) => (
            <AlertBlock key={a.alert_id} alert={a} rules={rules} acking={pending.has(a.alert_id)} onAcknowledge={onAcknowledge} fadeMs={fadeMs} />
          ))}
        </ul>
      )}
    </section>
  );
}

/** What an alert says about its reading: "95.0 °C now, which is also the peak · above 85 °C since 21:20:52". */
export function describeAlert(a: Alert, rules: AlertRule[] | undefined): string {
  const now = formatReading(a.last_value, a.rule, rules);
  const peak = a.peak_value === a.last_value ? `${now} now, which is also the peak` : `${now} now · peak ${a.peak_value.toFixed(1)}`;
  const rule = rules?.find((r) => r.id === a.rule);
  return rule ? `${peak} · ${describeThreshold(rule.breach, metricUnits[rule.metric])} since ${clockUTC(a.opened_at)}` : `${peak} · since ${clockUTC(a.opened_at)}`;
}

/** One alert's block; memoised, so a change to one alert re-renders only its block. */
const AlertBlock = memo(function AlertBlock({ alert: a, rules, acking, onAcknowledge, fadeMs }: { alert: FeedAlert; rules: AlertRule[] | undefined; acking: boolean; onAcknowledge: (alert: Alert) => Promise<boolean>; fadeMs: number }) {
  // An acknowledgement on its way shows at once, but never hides a resolve.
  const status = acking && a.status === "ACTIVE" ? "ACKNOWLEDGED" : a.status;
  const resolved = status === "RESOLVED";
  const label = `${a.drone_id} ${ruleLabel(a.rule)}`;
  const critical = a.severity === "CRITICAL";
  return (
    <li
      aria-label={label}
      data-status={status}
      className={cn("flex flex-col gap-2.5 border-t p-3.5 text-sm sm:px-4", critical ? "bg-status-critical/5" : "bg-status-warning/5", resolved && "pointer-events-none")}
      style={resolved ? { animation: `alert-fade ${fadeMs}ms linear forwards` } : undefined}
    >
      <div className="flex items-center gap-2">
        <SeverityBadge severity={a.severity} className="bg-card" />
        <span className="flex-1 font-semibold">{alertTypeName(a.rule)}</span>
        <Age at={a.opened_at} critical={critical} />
      </div>
      <p className={cn("text-[13px] tabular-nums", critical ? "text-status-critical" : "text-status-warning")}>{describeAlert(a, rules)}</p>
      <div>
        {status === "ACTIVE" ? (
          <Button size="sm" variant="outline" className="h-11 w-full bg-card md:h-8 md:w-auto" aria-label={`Acknowledge ${label}`} onClick={() => void onAcknowledge(a)}>
            Acknowledge
          </Button>
        ) : (
          <span className={cn("text-xs font-medium", resolved ? "text-status-nominal" : "text-muted-foreground")}>{resolved ? "Resolved" : "Acknowledged"}</span>
        )}
      </div>
    </li>
  );
});

/** How long the alert has been open, ticking on its own. */
function Age({ at, critical }: { at: string; critical: boolean }) {
  return <span className={cn("text-xs tabular-nums", critical ? "text-status-critical/80" : "text-status-warning/80")}>{agoShort(at, useNow())}</span>;
}
