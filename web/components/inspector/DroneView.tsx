"use client";

import Link from "next/link";
import { notFound } from "next/navigation";
import { useCallback, useMemo } from "react";

import { AlertFeedView } from "@/components/fleet/AlertFeed";
import { LogsPanel } from "@/components/logs/LogsPanel";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { type Alert, ApiError } from "@/lib/api";
import { ALERT_FADE_MS } from "@/lib/config";
import { useAlerts } from "@/lib/useAlerts";
import { useDroneFrame, useDroneSnapshot, useDroneState } from "@/lib/useDrone";

import { CommandPanel } from "./CommandPanel";
import { DroneHeader } from "./DroneHeader";
import { MetricCards, newestFrame } from "./MetricCards";
import { TelemetryChart } from "./TelemetryChart";

/**
 * The Drone Inspector (web dashboard design, "View 2"): header, metric
 * cards, the telemetry chart, the drone's open alerts, its command panel
 * and its live logs. On a wide screen the chart sits beside the alerts and
 * commands; narrow screens stack everything in one column. A drone the
 * server does not know gets the not-found page.
 */
export function DroneView({ droneId }: { droneId: string }) {
  const drone = useDroneState(droneId);
  const snapshot = useDroneSnapshot(droneId);
  const live = useDroneFrame(droneId);
  const feed = useAlerts(ALERT_FADE_MS);
  const { acknowledge } = feed;
  const alerts = useMemo(() => feed.alerts?.filter((a) => a.drone_id === droneId), [feed.alerts, droneId]);
  const announcements = useMemo(() => feed.announcements.filter((a) => a.droneId === droneId), [feed.announcements, droneId]);
  const onAcknowledge = useCallback((a: Alert) => void acknowledge(a), [acknowledge]);
  const back = (
    <Link href="/" className="w-fit text-sm underline underline-offset-4">
      Back to the fleet
    </Link>
  );
  if (drone.error instanceof ApiError && drone.error.status === 404) notFound();
  const frame = newestFrame(live, snapshot?.latest);
  return (
    <>
      {drone.data ? (
        <DroneHeader drone={drone.data} firmware={snapshot?.firmware_ver} frame={frame} />
      ) : drone.error ? (
        <span role="alert" className="flex items-center gap-2 text-sm text-status-critical">
          Could not load the drone: {drone.error.message}
          <Button size="sm" variant="outline" onClick={() => void drone.refetch()}>
            Retry
          </Button>
        </span>
      ) : (
        <div role="status" aria-busy="true" aria-label="Loading the drone" className="flex flex-wrap gap-3">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-6 w-32" />
          ))}
        </div>
      )}
      {feed.rulesError && (
        <p role="alert" className="flex items-center gap-2 text-sm text-status-critical">
          Could not load the alert rules, so breached metrics are not marked
          <Button size="sm" variant="outline" onClick={feed.refetchRules}>
            Retry
          </Button>
        </p>
      )}
      <MetricCards
        frame={frame}
        offline={drone.data?.status === "OFFLINE"}
        alerts={alerts ?? []}
        rules={feed.rules}
        loading={!drone.data && !drone.error}
      />
      <div className="grid grid-cols-1 gap-6 lg:grid-cols-3">
        <div className="min-w-0 lg:col-span-2">
          <TelemetryChart droneId={droneId} rules={feed.rules} />
        </div>
        <div className="flex min-w-0 flex-col gap-6">
          <AlertFeedView
            alerts={alerts}
            rules={feed.rules}
            error={feed.error}
            onRetry={feed.refetch}
            pending={feed.pending}
            onAcknowledge={onAcknowledge}
            announcements={announcements}
            fadeMs={ALERT_FADE_MS}
          />
          <CommandPanel droneId={droneId} status={drone.data?.status} />
        </div>
      </div>
      <LogsPanel device={droneId} defaultLevel="all" />
      {back}
    </>
  );
}
