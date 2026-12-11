"use client";

import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { useMemo } from "react";

import { LogsPanel } from "@/components/logs/LogsPanel";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import type { Alert } from "@/lib/api";
import { ALERT_FADE_MS } from "@/lib/config";
import { DEFAULT_LOW_BATTERY_PCT, type FleetFilters, parseFilters, visibleDrones, writeFilters } from "@/lib/fleetFilters";
import { thresholdsFor } from "@/lib/thresholds";
import { compareAlerts, useAlerts } from "@/lib/useAlerts";
import { useDebouncedText } from "@/lib/useDebouncedText";
import { useFleet } from "@/lib/useFleet";
import { useIsDesktop } from "@/lib/useMediaQuery";

import { AlertFeedView } from "./AlertFeed";
import { DroneCards } from "./DroneCards";
import { DroneTable } from "./DroneTable";
import { SummaryTiles } from "./SummaryTiles";

/**
 * The Fleet Dashboard: four KPI cards that filter the drone table, the
 * table with the alert panel beside it (each as tall as its own content,
 * top-aligned), and the fleet's live logs docked to the bottom of the
 * viewport. On a phone the three sit in tabs (Alerts, Drones, Logs), the
 * table is a list of cards and the logs are a card in the Logs tab.
 * Filters live in the URL, so a view can be shared or reloaded as it is.
 * The alert feed is loaded once here and shared by the cards (count and
 * breakdown), the table (alert types) and the panel, so they agree.
 */
export function FleetDashboard() {
  const { drones, summary, error, summaryError, refetch } = useFleet();
  const feed = useAlerts(ALERT_FADE_MS);
  const desktop = useIsDesktop();
  const retry = (
    <Button size="sm" variant="outline" onClick={refetch}>
      Retry
    </Button>
  );
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const filters = useMemo(() => parseFilters(new URLSearchParams(params.toString())), [params]);
  const lowPct = thresholdsFor(feed.rules, "battery_pct").warning?.value ?? DEFAULT_LOW_BATTERY_PCT;
  const shown = useMemo(() => (drones ? visibleDrones(drones.values(), filters, lowPct) : []), [drones, filters, lowPct]);
  // Each drone's open alerts, worst first, for the table's Alert column.
  const alertsByDrone = useMemo(() => {
    if (!feed.alerts) return undefined;
    const by = new Map<string, Alert[]>();
    for (const a of [...feed.alerts].sort(compareAlerts)) {
      if (a.status === "RESOLVED") continue;
      const list = by.get(a.drone_id) ?? [];
      list.push(a);
      by.set(a.drone_id, list);
    }
    return by;
  }, [feed.alerts]);
  // The drones' IDs for the log panel's device filter, undefined until they
  // load; the same list keeps its identity while only the drones' values change.
  const idsKey = drones ? [...drones.keys()].sort().join("\n") : "";
  const loaded = drones !== undefined;
  const droneIds = useMemo(() => (loaded ? (idsKey ? idsKey.split("\n") : []) : undefined), [loaded, idsKey]);

  const update = (change: Partial<FleetFilters>) => {
    const next = writeFilters(new URLSearchParams(params.toString()), { ...filters, ...change }).toString();
    router.replace(next ? `${pathname}?${next}` : pathname, { scroll: false });
  };
  // The ID filter's text follows the keyboard; the URL follows once typing pauses.
  const [text, type] = useDebouncedText(filters.q, (q) => update({ q }));

  const dronesView =
    error && !drones ? (
      <div role="alert" className="flex flex-col items-start gap-2 rounded-lg border p-4 text-sm text-status-critical">
        Could not load the drones: {error.message}
        {retry}
      </div>
    ) : !drones ? (
      <div role="status" aria-busy="true" aria-label="Loading drones" className="flex flex-col gap-2 rounded-xl border p-3">
        {[0, 1, 2, 3, 4, 5].map((i) => (
          <Skeleton key={i} className="h-8 w-full" />
        ))}
      </div>
    ) : desktop ? (
      <DroneTable drones={shown} total={drones.size} alertsByDrone={alertsByDrone} rules={feed.rules} filters={filters} onFilter={update} idText={text} onIdText={type} />
    ) : (
      <DroneCards drones={shown} total={drones.size} alertsByDrone={alertsByDrone} rules={feed.rules} filters={filters} onFilter={update} />
    );
  const alertsView = (
    <AlertFeedView
      alerts={feed.alerts}
      rules={feed.rules}
      error={feed.error}
      onRetry={feed.refetch}
      pending={feed.pending}
      onAcknowledge={feed.acknowledge}
      onAcknowledgeAll={feed.acknowledgeAll}
      announcements={feed.announcements}
      fadeMs={ALERT_FADE_MS}
    />
  );
  const open = feed.alerts?.filter((a) => a.status !== "RESOLVED").length;

  return (
    <div className="flex flex-col gap-4 sm:gap-5">
      {summaryError && !summary && (
        <div role="alert" className="flex flex-wrap items-center gap-2 rounded-lg border p-4 text-sm text-status-critical">
          Could not load the fleet counts: {summaryError.message}
          {retry}
        </div>
      )}
      <SummaryTiles summary={summary} failed={summaryError !== null} drones={drones?.values()} alerts={feed.alerts} rules={feed.rules} filters={filters} onFilter={update} />

      {desktop ? (
        <>
          <div className="grid items-start gap-5 lg:grid-cols-[minmax(0,2fr)_minmax(20rem,1fr)]">
            {dronesView}
            {alertsView}
          </div>
          <LogsPanel variant="docked" droneIds={droneIds} />
        </>
      ) : (
        <Tabs defaultValue="alerts" className="gap-4">
          <TabsList aria-label="Sections" className="grid w-full grid-cols-3 rounded-[10px] p-1 group-data-[orientation=horizontal]/tabs:h-auto">
            <TabsTrigger value="alerts" className="h-[38px] text-sm tabular-nums">
              {open === undefined ? "Alerts" : `Alerts ${open.toLocaleString("en-US")}`}
            </TabsTrigger>
            <TabsTrigger value="drones" className="h-[38px] text-sm">
              Drones
            </TabsTrigger>
            <TabsTrigger value="logs" className="h-[38px] text-sm">
              Logs
            </TabsTrigger>
          </TabsList>
          <TabsContent value="alerts">{alertsView}</TabsContent>
          <TabsContent value="drones">{dronesView}</TabsContent>
          <TabsContent value="logs">
            <LogsPanel variant="inline" droneIds={droneIds} />
          </TabsContent>
        </Tabs>
      )}
    </div>
  );
}
