"use client";

import Link from "next/link";
import { useCallback, useMemo } from "react";

import { AlertFeedView } from "@/components/fleet/AlertFeed";
import { Button } from "@/components/ui/button";
import { type Alert, ApiError } from "@/lib/api";
import { ALERT_FADE_MS } from "@/lib/config";
import { useAlerts } from "@/lib/useAlerts";
import { useDroneFrame, useDroneSnapshot, useDroneState } from "@/lib/useDrone";

import { CommandPanel } from "./CommandPanel";
import { DroneHeader } from "./DroneHeader";
import { MetricCards, newestFrame } from "./MetricCards";
import { TelemetryChart } from "./TelemetryChart";

/**
 * The drone page as the Drone Inspector takes shape (E10): header, metric
 * cards, the drone's open alerts, its telemetry chart and command panel. An unknown drone
 * gets a not-found message with a way back to the fleet.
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
  if (drone.error instanceof ApiError && drone.error.status === 404) {
    return (
      <>
        <p role="alert" className="text-muted-foreground">
          No drone {droneId} has reported.
        </p>
        {back}
      </>
    );
  }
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
        <span className="text-sm text-muted-foreground">Loading…</span>
      )}
      {feed.rulesError && (
        <p role="alert" className="flex items-center gap-2 text-sm text-status-critical">
          Could not load the alert rules, so breached metrics are not marked
          <Button size="sm" variant="outline" onClick={feed.refetchRules}>
            Retry
          </Button>
        </p>
      )}
      <MetricCards frame={frame} alerts={alerts ?? []} rules={feed.rules} />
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
      <TelemetryChart droneId={droneId} rules={feed.rules} />
      <CommandPanel droneId={droneId} status={drone.data?.status} />
      {back}
    </>
  );
}
