"use client";

import { Copy } from "lucide-react";
import { useState } from "react";

import { BatteryBar } from "@/components/common/BatteryBar";
import { ThresholdValue } from "@/components/common/ThresholdValue";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import type { Alert, AlertRule, DroneDetail, DroneState } from "@/lib/api";
import { copyText } from "@/lib/clipboard";
import type { FrameClass } from "@/lib/live";
import { describeThreshold, metricUnits, thresholdsFor } from "@/lib/thresholds";
import { ago } from "@/lib/time";
import { useNow } from "@/lib/useNow";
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

/** A flight status as a word: "FLYING" → "Flying". */
export function flightStatusLabel(status: string): string {
  return status.charAt(0) + status.slice(1).toLowerCase().replaceAll("_", " ");
}

/** The dot beside a flight status: blue flying, amber returning, green charging, grey otherwise. */
const flightDot: Record<string, string> = { FLYING: "bg-status-info", RETURNING: "bg-status-warning", CHARGING: "bg-status-nominal" };

/**
 * The open (Active or Acknowledged) alert breaching each metric, the most
 * severe if several: a card shows its rule as breached while it is open,
 * which follows the alert engine's thresholds, hysteresis and `for`.
 */
export function breaches(alerts: readonly Alert[], rules: AlertRule[] | undefined): Map<Metric, Alert> {
  const out = new Map<Metric, Alert>();
  for (const a of alerts) {
    const metric = rules?.find((r) => r.id === a.rule)?.metric;
    if (!metric || a.status === "RESOLVED") continue;
    const have = out.get(metric);
    if (!have || (a.severity === "CRITICAL" && have.severity !== "CRITICAL")) out.set(metric, a);
  }
  return out;
}

const cards: { label: string; metric?: Metric }[] = [
  { label: "Motor temperature", metric: "motor_temp_c" },
  { label: "Battery", metric: "battery_pct" },
  { label: "Signal", metric: "signal_dbm" },
  { label: "Flight status" },
  { label: "Location" },
];

/**
 * The drone page's five reading cards: motor temperature, battery, signal,
 * flight status and location. A card turns amber (WARN) or red (CRITICAL)
 * while its rule is breached, saying which threshold ("Critical above
 * 85 °C"). A value from a stale frame is dimmed, with its age; so are an
 * Offline drone's values, until a current frame arrives after it went
 * Offline. On phones the cards form a 2 × 2 grid with the location as a
 * full-width row.
 */
export function MetricCards({
  frame,
  offline,
  alerts,
  rules,
  lastSeenAt,
  loading = false,
}: {
  frame: ShownFrame | undefined;
  /** Whether the drone is still loading: the cards pulse instead of showing a dash. */
  loading?: boolean;
  /** Whether the drone is Offline. */
  offline: boolean;
  /** The drone's alerts. */
  alerts: readonly Alert[];
  rules: AlertRule[] | undefined;
  /** When the drone was last heard from, for the Signal card. */
  lastSeenAt: DroneState["last_seen_at"];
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
    <ul aria-label="Metrics" className="grid grid-cols-2 gap-2.5 sm:gap-3 md:grid-cols-5">
      {cards.map((c) => {
        const alert = c.metric && breached.get(c.metric);
        const severity = alert ? alert.severity : undefined;
        const rule = alert && rules?.find((r) => r.id === alert.rule);
        const location = c.label === "Location";
        return (
          <li
            key={c.label}
            aria-label={c.label}
            data-severity={severity}
            data-stale={stale || undefined}
            className={cn(
              "flex flex-col gap-1 rounded-xl border bg-card p-3 text-card-foreground shadow-sm sm:px-4 sm:py-3.5",
              severity === "WARN" && "border-status-warning/50 bg-status-warning/5",
              severity === "CRITICAL" && "border-status-critical/50 bg-status-critical/5",
              location && "col-span-2 flex-row items-center gap-2 py-1 pr-1 md:col-span-1 md:flex-col md:items-stretch md:gap-1 md:py-3.5 md:pr-4",
            )}
          >
            <span className={cn("flex items-center justify-between text-xs sm:text-[13px]", severity === "CRITICAL" ? "text-status-critical" : severity === "WARN" ? "text-status-warning" : "text-muted-foreground")}>
              {c.label}
            </span>
            <span
              className={cn(
                "flex min-w-0 flex-1 items-center gap-2 text-lg font-semibold tabular-nums sm:text-2xl",
                location && "text-[15px] sm:text-lg",
                severity === "WARN" && "text-status-warning",
                severity === "CRITICAL" && "text-status-critical",
                stale && "opacity-60",
              )}
            >
              {frame ? (
                <Value label={c.label} frame={frame} rules={rules} />
              ) : loading ? (
                <>
                  <span className="sr-only">Loading</span>
                  <Skeleton className="h-6 w-20" />
                </>
              ) : (
                "—"
              )}
            </span>
            {location && frame && (
              <Button size="icon-sm" variant="ghost" aria-label="Copy coordinates" className="size-11 text-muted-foreground md:size-7" onClick={() => void copyText(formatLocation(frame), "Coordinates")}>
                <Copy aria-hidden="true" />
              </Button>
            )}
            {c.label === "Battery" && frame && <BatteryBar pct={frame.battery_pct} value="none" size="full" className="mt-1" />}
            {c.label === "Signal" && !stale && <LastSeen at={lastSeenAt} />}
            {alert && (
              <span className={cn("text-xs", severity === "CRITICAL" ? "text-status-critical" : "text-status-warning")}>
                {severity === "CRITICAL" ? "Critical" : "Warning"}
                {rule && c.metric ? ` ${describeThreshold(rule.breach, metricUnits[c.metric])}` : `: ${alert.rule.replaceAll("_", " ")}`}
              </span>
            )}
            {stale && frame && <StaleAge why={why} timestamp={frame.timestamp} />}
          </li>
        );
      })}
    </ul>
  );
}

/** A card's reading. */
function Value({ label, frame: f, rules }: { label: string; frame: ShownFrame; rules: AlertRule[] | undefined }) {
  switch (label) {
    case "Motor temperature":
      return <ThresholdValue value={f.motor_temp_c} thresholds={thresholdsFor(rules, "motor_temp_c")} unit=" °C" className="font-semibold" />;
    case "Battery":
      return <>{f.battery_pct.toFixed(1)}%</>;
    case "Signal":
      return <>{f.signal_dbm.toFixed(0)} dBm</>;
    case "Flight status":
      return (
        <>
          <span aria-hidden="true" className={cn("size-2 shrink-0 rounded-full sm:size-[9px]", flightDot[f.status] ?? "bg-muted-foreground")} />
          {flightStatusLabel(f.status)}
        </>
      );
    default:
      return <span className="truncate">{formatLocation(f)}</span>;
  }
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

/** "Last seen just now", ticking on its own. */
function LastSeen({ at }: { at: string | undefined }) {
  const now = useNow();
  return <span className="text-xs text-muted-foreground">Last seen {ago(at, now)}</span>;
}
