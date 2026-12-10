"use client";

import Link from "next/link";
import { memo } from "react";

import { SeverityBadge } from "@/components/common/SeverityBadge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import type { Alert, AlertRule } from "@/lib/api";
import { ALERT_FADE_MS } from "@/lib/config";
import { ago } from "@/lib/time";
import { type FeedAlert, formatReading, ruleLabel, useAlerts } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

/**
 * The alert feed (web dashboard design, "Fleet Dashboard"), live. It keeps
 * its own subscription, so alert traffic re-renders the feed only, not the
 * rest of the dashboard.
 */
export function AlertFeed({ fadeMs = ALERT_FADE_MS }: { fadeMs?: number }) {
  const f = useAlerts(fadeMs);
  return (
    <AlertFeedView
      alerts={f.alerts}
      rules={f.rules}
      error={f.error}
      onRetry={f.refetch}
      pending={f.pending}
      onAcknowledge={(a) => void f.acknowledge(a)}
      announcements={f.announcements}
      fadeMs={fadeMs}
    />
  );
}

export type AlertFeedViewProps = {
  /** The feed's alerts, in order; undefined while they load. */
  alerts: FeedAlert[] | undefined;
  rules: AlertRule[] | undefined;
  /** The last load's error, if it failed. */
  error: Error | null;
  onRetry: () => void;
  /** Alerts whose acknowledgement is on its way. */
  pending: ReadonlySet<string>;
  onAcknowledge: (alert: Alert) => void;
  /** New alerts, for the live region, oldest first. */
  announcements: { id: number; text: string }[];
  fadeMs: number;
};

/**
 * Active and Acknowledged alerts, most severe and newest first. Each card
 * shows the severity, drone, rule, current and peak value and time open;
 * Active ones are acknowledged in one click. A resolved alert fades out.
 */
export function AlertFeedView({ alerts, rules, error, onRetry, pending, onAcknowledge, announcements, fadeMs }: AlertFeedViewProps) {
  const open = alerts?.filter((a) => a.status !== "RESOLVED").length ?? 0;
  return (
    <section aria-labelledby="alerts-heading" className="flex min-w-0 flex-col gap-3">
      <h2 id="alerts-heading" className="text-lg font-semibold">
        Alerts{alerts && <span className="ml-2 text-sm font-normal text-muted-foreground">{open.toLocaleString("en-US")} open</span>}
      </h2>
      <div role="log" aria-label="New alerts" aria-live="polite" aria-relevant="additions" className="sr-only">
        {announcements.map((a) => (
          <p key={a.id}>{a.text}</p>
        ))}
      </div>
      {error && alerts && (
        <p role="alert" className="flex items-center justify-between gap-2 text-sm text-status-critical">
          Could not refresh the alerts
          <Button size="sm" variant="outline" onClick={onRetry}>
            Retry
          </Button>
        </p>
      )}
      {error && !alerts ? (
        <div role="alert" className="flex flex-col items-start gap-2 rounded-lg border p-4 text-sm text-status-critical">
          Could not load the alerts: {error.message}
          <Button size="sm" variant="outline" onClick={onRetry}>
            Retry
          </Button>
        </div>
      ) : !alerts ? (
        <div role="status" aria-busy="true" aria-label="Loading alerts" className="flex flex-col gap-2">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-24 rounded-lg border" />
          ))}
        </div>
      ) : alerts.length === 0 ? (
        <p className="rounded-lg border p-6 text-center text-sm text-muted-foreground">No open alerts</p>
      ) : (
        <ul aria-label="Open alerts" className="flex max-h-[32rem] flex-col gap-2 overflow-y-auto">
          {alerts.map((a) => (
            <AlertCard key={a.alert_id} alert={a} rules={rules} acking={pending.has(a.alert_id)} onAcknowledge={onAcknowledge} fadeMs={fadeMs} />
          ))}
        </ul>
      )}
    </section>
  );
}

/** One alert's card; memoised, so a change to one alert re-renders only its card. */
const AlertCard = memo(function AlertCard({
  alert: a,
  rules,
  acking,
  onAcknowledge,
  fadeMs,
}: {
  alert: FeedAlert;
  rules: AlertRule[] | undefined;
  acking: boolean;
  onAcknowledge: (alert: Alert) => void;
  fadeMs: number;
}) {
  // An acknowledgement on its way shows at once, but never hides a resolve.
  const status = acking && a.status === "ACTIVE" ? "ACKNOWLEDGED" : a.status;
  const resolved = status === "RESOLVED";
  return (
    <li
      aria-label={`${a.drone_id} ${ruleLabel(a.rule)}`}
      className={cn("flex flex-col gap-1 rounded-lg border bg-card p-3 text-sm text-card-foreground", resolved && "pointer-events-none")}
      style={resolved ? { animation: `alert-fade ${fadeMs}ms linear forwards` } : undefined}
      data-status={status}
    >
      <div className="flex items-center gap-2">
        <SeverityBadge severity={a.severity} />
        <Link href={`/drones/${a.drone_id}`} className="font-medium underline-offset-4 hover:underline">
          {a.drone_id}
        </Link>
        <span className="text-muted-foreground">{ruleLabel(a.rule)}</span>
      </div>
      <div className="tabular-nums text-muted-foreground">
        Now <span className="text-foreground">{formatReading(a.last_value, a.rule, rules)}</span> · Peak{" "}
        <span className="text-foreground">{formatReading(a.peak_value, a.rule, rules)}</span> · Opened <Ago at={a.opened_at} />
      </div>
      <div className="flex items-center justify-between gap-2">
        <span className={cn("text-xs font-medium", status === "ACTIVE" && "text-status-critical", resolved && "text-status-nominal")}>
          {status === "ACTIVE" ? "Active" : status === "ACKNOWLEDGED" ? "Acknowledged" : "Resolved"}
        </span>
        {status === "ACTIVE" && (
          <Button size="sm" variant="outline" onClick={() => onAcknowledge(a)} aria-label={`Acknowledge ${a.drone_id} ${ruleLabel(a.rule)}`}>
            Acknowledge
          </Button>
        )}
      </div>
    </li>
  );
});

/** "4 min ago", kept current by its own clock, so the card around it does not re-render each second. */
function Ago({ at }: { at: string }) {
  return <>{ago(at, useNow())}</>;
}
