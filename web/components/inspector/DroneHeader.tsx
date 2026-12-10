"use client";

import { Copy } from "lucide-react";
import Link from "next/link";

import { StatusDot, presenceLabel } from "@/components/common/StatusDot";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import type { Alert, DroneState } from "@/lib/api";
import { copyText } from "@/lib/clipboard";
import { severityRank } from "@/lib/fleetFilters";
import { ago, agoShort } from "@/lib/time";
import { alertTypeName } from "@/lib/useAlerts";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

import type { ShownFrame } from "./MetricCards";

/** The drone's worst open alert, for the badge beside its name. */
export function worstOpen(alerts: readonly Alert[] | undefined): Alert | undefined {
  let worst: Alert | undefined;
  for (const a of alerts ?? []) {
    if (a.status === "RESOLVED") continue;
    if (!worst || severityRank(a.severity) > severityRank(worst.severity) || (a.severity === worst.severity && a.opened_at < worst.opened_at)) worst = a;
  }
  return worst;
}

/**
 * The drone page's head: a link back to the fleet, the drone's name with its
 * presence and its worst open alert as badges, Return to base, and under
 * them the firmware and the boot the latest frame came from, with a button
 * to copy the boot ID. The boot follows the drone's current and stale
 * frames, never late ones. On phones the Return to base button lives in a
 * bar at the bottom of the page instead (returnToBase is left out here).
 */
export function DroneHeader({
  droneId,
  drone,
  firmware,
  frame,
  alerts,
  loading = false,
  onReturnToBase,
  compact = false,
}: {
  droneId: string;
  drone: DroneState | undefined;
  firmware: string | undefined;
  frame: ShownFrame | undefined;
  alerts: readonly Alert[] | undefined;
  /** The drone is still loading: the badges pulse. */
  loading?: boolean;
  /** Shows a Return to base button when given. */
  onReturnToBase?: () => void;
  /** The phone layout: the badges on their own line, the boot in the Details list. */
  compact?: boolean;
}) {
  const worst = worstOpen(alerts);
  return (
    <div role="group" aria-label="Drone" className="flex flex-col gap-1.5">
      <Link href="/" className="w-fit rounded text-[13px] text-muted-foreground hover:text-foreground">
        ← Back to fleet
      </Link>
      <div className={cn("flex flex-wrap items-center gap-x-3 gap-y-1.5", compact && "flex-col items-start")}>
        <h1 className="font-mono text-2xl font-medium tracking-tight sm:text-[26px]">{droneId}</h1>
        <div className="flex flex-wrap items-center gap-1.5 sm:gap-3">
          {/* Only presence is announced: the rest changes every second. */}
          <span aria-live="polite">
            {drone ? (
              <Badge
                variant="outline"
                data-status={drone.status}
                className={cn("gap-1.5 rounded-md", drone.status === "ONLINE" && "border-status-nominal/40 bg-status-nominal/10 text-status-nominal", drone.status === "OFFLINE" && "text-status-offline")}
              >
                <StatusDot status={drone.status} className="size-[7px]" />
                {presenceLabel[drone.status]} · <LastSeen at={drone.last_seen_at} short={compact} />
              </Badge>
            ) : (
              loading && <Skeleton className="h-5 w-28" />
            )}
          </span>
          {worst && (
            <Badge
              variant="outline"
              data-severity={worst.severity}
              className={cn("rounded-md", worst.severity === "CRITICAL" ? "border-status-critical/40 bg-status-critical/10 text-status-critical" : "border-status-warning/40 bg-status-warning/10 text-status-warning")}
            >
              {worst.severity === "CRITICAL" ? "Critical" : "Warning"} · {alertTypeName(worst.rule)}
              {!compact && (
                <>
                  {" · "}
                  <Age at={worst.opened_at} />
                </>
              )}
            </Badge>
          )}
        </div>
        {onReturnToBase && (
          <Button onClick={onReturnToBase} className="ml-auto">
            Return to base
          </Button>
        )}
      </div>
      {!compact && (
        <dl className="flex flex-wrap items-center gap-x-1.5 text-[13px] text-muted-foreground">
          <div className="flex items-center gap-1.5">
            <dt>Firmware</dt>
            <dd>{firmware ?? "—"}</dd>
          </div>
          <div className="flex items-center gap-1.5 before:content-['·']">
            <dt>Boot</dt>
            <dd className="flex items-center gap-1 font-mono text-xs text-foreground/70">
              {frame?.boot_id ?? "—"}
              {frame && (
                <Button size="icon-xs" variant="ghost" aria-label="Copy boot ID" className="text-muted-foreground" onClick={() => void copyText(frame.boot_id, "Boot ID")}>
                  <Copy aria-hidden="true" />
                </Button>
              )}
            </dd>
          </div>
        </dl>
      )}
    </div>
  );
}

/** How long ago the drone was last heard from, ticking each second on its own. */
function LastSeen({ at, short }: { at: string | undefined; short: boolean }) {
  const now = useNow();
  return <time dateTime={at}>{short ? agoShort(at, now) : ago(at, now)}</time>;
}

/** How long an alert has been open: "1 min", ticking on its own. */
function Age({ at }: { at: string }) {
  return <>{agoShort(at, useNow())}</>;
}
