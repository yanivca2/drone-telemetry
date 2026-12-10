"use client";

import { notFound } from "next/navigation";
import { useMemo } from "react";

import { LogsPanel } from "@/components/logs/LogsPanel";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ApiError } from "@/lib/api";
import { ALERT_FADE_MS } from "@/lib/config";
import { useAlerts } from "@/lib/useAlerts";
import { useCommands } from "@/lib/useCommands";
import { useDroneFrame, useDroneSnapshot, useDroneState } from "@/lib/useDrone";
import { useIsDesktop } from "@/lib/useMediaQuery";
import { cn } from "@/lib/utils";

import { CommandPanel } from "./CommandPanel";
import { DroneAlerts } from "./DroneAlerts";
import { DroneDetails } from "./DroneDetails";
import { DroneHeader } from "./DroneHeader";
import { MetricCards, newestFrame } from "./MetricCards";
import { TelemetryChart } from "./TelemetryChart";

/**
 * The drone page (web dashboard design, "View 2"): the header with Return to
 * base, five reading cards, the telemetry card beside the alerts and
 * commands cards, and the drone's live logs. On a phone the cards sit in
 * tabs (Overview, Commands with a Details list, Logs) and Return to base in
 * a bar fixed to the bottom. A drone the server does not know gets the
 * not-found page.
 */
export function DroneView({ droneId }: { droneId: string }) {
  const desktop = useIsDesktop();
  const drone = useDroneState(droneId);
  const snapshot = useDroneSnapshot(droneId);
  const live = useDroneFrame(droneId);
  const feed = useAlerts(ALERT_FADE_MS);
  const commands = useCommands(droneId);
  const alerts = useMemo(() => feed.alerts?.filter((a) => a.drone_id === droneId), [feed.alerts, droneId]);
  const announcements = useMemo(() => feed.announcements.filter((a) => a.droneId === droneId), [feed.announcements, droneId]);
  if (drone.error instanceof ApiError && drone.error.status === 404) notFound();
  const frame = newestFrame(live, snapshot?.latest);
  const loading = !drone.data && !drone.error;
  const returnToBase = () => commands.send({ type: "RETURN_TO_BASE" });
  const alertsCard = <DroneAlerts alerts={alerts} rules={feed.rules} error={feed.error} onRetry={feed.refetch} pending={feed.pending} onAcknowledge={feed.acknowledge} announcements={announcements} fadeMs={ALERT_FADE_MS} />;
  return (
    <div className={cn("flex flex-col gap-4 sm:gap-5", !desktop && "pb-24")}>
      <DroneHeader droneId={droneId} drone={drone.data} firmware={snapshot?.firmware_ver} frame={frame} alerts={alerts} loading={loading} onReturnToBase={desktop ? returnToBase : undefined} compact={!desktop} />
      {drone.error && !drone.data && (
        <span role="alert" className="flex items-center gap-2 text-sm text-status-critical">
          Could not load the drone: {drone.error.message}
          <Button size="sm" variant="outline" onClick={() => void drone.refetch()}>
            Retry
          </Button>
        </span>
      )}
      {feed.rulesError && (
        <p role="alert" className="flex items-center gap-2 text-sm text-status-critical">
          Could not load the alert rules, so breached metrics are not marked
          <Button size="sm" variant="outline" onClick={feed.refetchRules}>
            Retry
          </Button>
        </p>
      )}
      <MetricCards frame={frame} offline={drone.data?.status === "OFFLINE"} alerts={alerts ?? []} rules={feed.rules} lastSeenAt={drone.data?.last_seen_at} loading={loading} />
      {desktop ? (
        <>
          <div className="grid gap-5 lg:grid-cols-[minmax(0,2fr)_minmax(20rem,1fr)]">
            <TelemetryChart droneId={droneId} rules={feed.rules} />
            <div className="flex min-w-0 flex-col gap-5">
              {alertsCard}
              <CommandPanel droneId={droneId} status={drone.data?.status} commands={commands} />
            </div>
          </div>
          <LogsPanel device={droneId} defaultLevel="info" />
        </>
      ) : (
        <>
          <Tabs defaultValue="overview" className="gap-4">
            <TabsList aria-label="Sections" className="grid w-full grid-cols-3 rounded-[10px] p-1 group-data-[orientation=horizontal]/tabs:h-auto">
              <TabsTrigger value="overview" className="h-[38px] text-sm">
                Overview
              </TabsTrigger>
              <TabsTrigger value="commands" className="h-[38px] text-sm">
                Commands
              </TabsTrigger>
              <TabsTrigger value="logs" className="h-[38px] text-sm">
                Logs
              </TabsTrigger>
            </TabsList>
            <TabsContent value="overview" className="flex flex-col gap-4">
              {alertsCard}
              <TelemetryChart droneId={droneId} rules={feed.rules} compact />
            </TabsContent>
            <TabsContent value="commands" className="flex flex-col gap-4">
              <CommandPanel droneId={droneId} status={drone.data?.status} commands={commands} compact />
              <DroneDetails firmware={snapshot?.firmware_ver} frame={frame} lastSeenAt={drone.data?.last_seen_at} />
            </TabsContent>
            <TabsContent value="logs">
              <LogsPanel device={droneId} defaultLevel="info" />
            </TabsContent>
          </Tabs>
          {/* Within thumb reach whatever is scrolled; the page leaves room for it at its foot. */}
          <div className="fixed inset-x-0 bottom-0 z-10 flex border-t bg-background p-3 pb-[max(env(safe-area-inset-bottom),1.25rem)] shadow-[0_-4px_16px_rgba(0,0,0,.04)]">
            <Button onClick={returnToBase} className="h-12 flex-1 rounded-[10px] text-[15px]">
              Return to base
            </Button>
          </div>
        </>
      )}
    </div>
  );
}
