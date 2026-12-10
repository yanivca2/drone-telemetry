import { TriangleAlert } from "lucide-react";
import { useState } from "react";

import type { Alert, AlertRule, DroneDetail } from "@/lib/api";
import type { FrameClass } from "@/lib/live";
import { ago } from "@/lib/time";
import { ruleLabel } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";
import { Skeleton } from "@/components/ui/skeleton";
import { cn } from "@/lib/utils";

/**
 * A frame the cards and header show: from the telemetry stream (current or
 * stale, with its class) or, before the first one, the drone's REST
 * snapshot (no class).
 */
export type ShownFrame = NonNullable<DroneDetail["latest"]> & { class?: FrameClass };

type Metric = AlertRule["metric"];

/**
 * The newer of the live frame and the snapshot's latest: by seq within a
 * boot, else by timestamp. A snapshot reloaded after the stream skipped
 * frames can be the newer one; on a tie the live frame, which has a class.
 */
export function newestFrame(live: ShownFrame | undefined, snapshot: ShownFrame | null | undefined): ShownFrame | undefined {
  if (!live || !snapshot) return live ?? snapshot ?? undefined;
  const newer = live.boot_id === snapshot.boot_id ? snapshot.seq > live.seq : Date.parse(snapshot.timestamp) > Date.parse(live.timestamp);
  return newer ? snapshot : live;
}

/** A position as "52.37000, 4.89000" (latitude, longitude). */
export function formatLocation(f: Pick<ShownFrame, "location">): string {
  return `${f.location.lat.toFixed(5)}, ${f.location.lon.toFixed(5)}`;
}

const cards: { label: string; metric?: Metric; value: (f: ShownFrame) => string }[] = [
  { label: "Battery", metric: "battery_pct", value: (f) => `${f.battery_pct.toFixed(1)} %` },
  { label: "Motor temperature", metric: "motor_temp_c", value: (f) => `${f.motor_temp_c.toFixed(1)} °C` },
  { label: "Signal", metric: "signal_dbm", value: (f) => `${f.signal_dbm.toFixed(0)} dBm` },
  { label: "Flight status", value: (f) => f.status },
  { label: "Location", value: formatLocation },
];

/**
 * The open (Active or Acknowledged) alert breaching each metric, the most
 * severe if several: a card shows its rule as breached while it is open,
 * which follows the alert engine's thresholds, hysteresis and `for`.
 */
export function breaches(alerts: Alert[], rules: AlertRule[] | undefined): Map<Metric, Alert> {
  const out = new Map<Metric, Alert>();
  for (const a of alerts) {
    const metric = rules?.find((r) => r.id === a.rule)?.metric;
    if (!metric || a.status === "RESOLVED") continue;
    const have = out.get(metric);
    if (!have || (a.severity === "CRITICAL" && have.severity !== "CRITICAL")) out.set(metric, a);
  }
  return out;
}

/**
 * The Drone Inspector's metric cards: battery, motor temperature, signal,
 * flight status and location. A card turns amber (WARN) or red (CRITICAL)
 * while its rule is breached. A value from a stale frame is dimmed, with
 * its age; so are an Offline drone's values, until a current frame arrives
 * after it went Offline.
 */
export function MetricCards({
  frame,
  offline,
  alerts,
  rules,
  loading = false,
}: {
  frame: ShownFrame | undefined;
  /** Whether the drone is still loading: the cards pulse instead of showing a dash. */
  loading?: boolean;
  /** Whether the drone is Offline. */
  offline: boolean;
  /** The drone's alerts. */
  alerts: Alert[];
  rules: AlertRule[] | undefined;
}) {
  const breached = breaches(alerts, rules);
  // The frame shown when the drone last went Offline: until a newer current
  // frame replaces it, the cards show old values.
  const [went, setWent] = useState<{ offline: boolean; frame?: ShownFrame }>({ offline: false });
  if (went.offline !== offline) setWent({ offline, frame });
  const old = offline && !(frame?.class === "current" && frame !== went.frame);
  const stale = frame?.class === "stale" || old;
  const why = frame?.class === "stale" ? "Stale" : "Offline";
  return (
    <ul aria-label="Metrics" className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
      {cards.map((c) => {
        const alert = c.metric && breached.get(c.metric);
        const severity = alert ? alert.severity : undefined;
        return (
          <li
            key={c.label}
            aria-label={c.label}
            data-severity={severity}
            data-stale={stale || undefined}
            className={cn(
              "flex flex-col gap-1 rounded-lg border bg-card p-3 text-card-foreground",
              severity === "WARN" && "border-status-warning",
              severity === "CRITICAL" && "border-status-critical",
            )}
          >
            <span className="text-xs text-muted-foreground">{c.label}</span>
            <span
              className={cn(
                "text-lg font-semibold tabular-nums",
                severity === "WARN" && "text-status-warning",
                severity === "CRITICAL" && "text-status-critical",
                stale && "opacity-60",
              )}
            >
              {frame ? (
                c.value(frame)
              ) : loading ? (
                <>
                  <span className="sr-only">Loading</span>
                  <Skeleton className="mt-1 h-6 w-20" />
                </>
              ) : (
                "—"
              )}
            </span>
            {alert && (
              <span className={cn("flex items-center gap-1 text-xs", severity === "CRITICAL" ? "text-status-critical" : "text-status-warning")}>
                <TriangleAlert aria-hidden="true" className="size-3" />
                {severity === "CRITICAL" ? "Critical" : "Warning"}: {ruleLabel(alert.rule)}
              </span>
            )}
            {stale && frame && <StaleAge why={why} timestamp={frame.timestamp} />}
          </li>
        );
      })}
    </ul>
  );
}

/** An old value's age, and why it is old, ticking each second on its own. */
function StaleAge({ why, timestamp }: { why: string; timestamp: string }) {
  const now = useNow();
  return (
    <span className="text-xs text-muted-foreground">
      {why} · {ago(timestamp, now)}
    </span>
  );
}
