"use client";

import { Search } from "lucide-react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { useMemo } from "react";

import { LiveLogView } from "@/components/logs/LiveLogView";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { type FleetFilters, type Presence, parseFilters, visibleDrones, writeFilters } from "@/lib/fleetFilters";
import { useDebouncedText } from "@/lib/useDebouncedText";
import { useFleet } from "@/lib/useFleet";

import { AlertFeed } from "./AlertFeed";
import { DroneTable } from "./DroneTable";
import { SummaryTiles } from "./SummaryTiles";

const chips: { status: Presence; label: string }[] = [
  { status: "ONLINE", label: "Online" },
  { status: "OFFLINE", label: "Offline" },
  { status: "UNKNOWN", label: "Unknown" },
];

/**
 * The Fleet Dashboard: counts first, then the filterable drone list with the
 * alert feed beside it (below it on narrower screens), then the fleet's live
 * logs. Filters live in the URL, so a view can be shared or reloaded as it is.
 */
export function FleetDashboard() {
  const { drones, summary, error, summaryError, refetch } = useFleet();
  const retry = (
    <Button size="sm" variant="outline" onClick={refetch}>
      Retry
    </Button>
  );
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const filters = useMemo(() => parseFilters(new URLSearchParams(params.toString())), [params]);
  const shown = useMemo(() => (drones ? visibleDrones(drones.values(), filters) : []), [drones, filters]);
  // The drones' IDs for the log view's device search, undefined until they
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

  const toggle = (status: Presence) => {
    const next = new Set(filters.status);
    if (next.has(status)) next.delete(status);
    else next.add(status);
    update({ status: next });
  };

  return (
    <div className="flex flex-col gap-6">
      {summaryError && !summary && (
        <div role="alert" className="flex flex-wrap items-center gap-2 rounded-lg border p-4 text-sm text-status-critical">
          Could not load the fleet counts: {summaryError.message}
          {retry}
        </div>
      )}
      <SummaryTiles summary={summary} failed={summaryError !== null} />

      <div className="grid gap-6 lg:grid-cols-[minmax(0,2fr)_minmax(18rem,1fr)]">
        <section aria-labelledby="drones-heading" className="flex min-w-0 flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <h2 id="drones-heading" className="mr-auto text-lg font-semibold">
              Drones{drones && <span className="ml-2 text-sm font-normal text-muted-foreground">{shown.length.toLocaleString("en-US")} shown</span>}
            </h2>
            <div role="group" aria-label="Status" className="flex gap-1">
              {chips.map(({ status, label }) => (
                <Button key={status} size="sm" variant={filters.status.has(status) ? "secondary" : "outline"} aria-pressed={filters.status.has(status)} onClick={() => toggle(status)}>
                  {label}
                </Button>
              ))}
            </div>
            <Button size="sm" variant={filters.hasAlert ? "secondary" : "outline"} aria-pressed={filters.hasAlert} onClick={() => update({ hasAlert: !filters.hasAlert })}>
              Has alert
            </Button>
            <div className="relative w-full sm:w-48">
              <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input type="search" aria-label="Filter by drone ID" placeholder="Filter by ID" value={text} onChange={(e) => type(e.target.value)} className="h-8 pl-8" />
            </div>
          </div>
          {error && !drones ? (
            <div role="alert" className="flex flex-col items-start gap-2 rounded-lg border p-4 text-sm text-status-critical">
              Could not load the drones: {error.message}
              {retry}
            </div>
          ) : !drones ? (
            <div role="status" aria-busy="true" aria-label="Loading drones" className="flex flex-col gap-2 rounded-lg border p-3">
              {[0, 1, 2, 3, 4, 5].map((i) => (
                <Skeleton key={i} className="h-8 w-full" />
              ))}
            </div>
          ) : (
            <DroneTable drones={shown} />
          )}
        </section>
        <AlertFeed />
      </div>

      <LiveLogView droneIds={droneIds} />
    </div>
  );
}
