"use client";

import { Search } from "lucide-react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { useEffect, useMemo, useRef, useState } from "react";

import { LiveLogView } from "@/components/logs/LiveLogView";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { type FleetFilters, type Presence, parseFilters, visibleDrones, writeFilters } from "@/lib/fleetFilters";
import { useFleet } from "@/lib/useFleet";

import { DroneTable } from "./DroneTable";
import { SummaryTiles } from "./SummaryTiles";

/** How long the ID filter waits after the last keystroke before it updates the URL. */
export const SEARCH_DEBOUNCE_MS = 250;

const chips: { status: Presence; label: string }[] = [
  { status: "ONLINE", label: "Online" },
  { status: "OFFLINE", label: "Offline" },
  { status: "UNKNOWN", label: "Unknown" },
];

/**
 * The Fleet Dashboard: counts first, then the filterable drone list, then
 * the fleet's live logs. Filters live in the URL, so a view can be shared or
 * reloaded as it is.
 */
export function FleetDashboard() {
  const { drones, summary, error } = useFleet();
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const filters = useMemo(() => parseFilters(new URLSearchParams(params.toString())), [params]);
  const shown = useMemo(() => (drones ? visibleDrones(drones.values(), filters) : []), [drones, filters]);

  const update = (change: Partial<FleetFilters>) => {
    const next = writeFilters(new URLSearchParams(params.toString()), { ...filters, ...change }).toString();
    router.replace(next ? `${pathname}?${next}` : pathname, { scroll: false });
  };
  // The ID filter's text lives here while it is typed, so no keystroke waits
  // for the URL; the URL follows once typing pauses. A change of the URL from
  // elsewhere (back, forward, a link) replaces the text unless a write of
  // ours is still pending.
  const [text, setText] = useState(filters.q);
  const [urlQ, setUrlQ] = useState(filters.q);
  const pending = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  if (filters.q !== urlQ) {
    setUrlQ(filters.q);
    if (pending.current === undefined) setText(filters.q);
  }
  useEffect(() => () => clearTimeout(pending.current), []);
  const type = (q: string) => {
    setText(q);
    clearTimeout(pending.current);
    pending.current = setTimeout(() => {
      pending.current = undefined;
      update({ q });
    }, SEARCH_DEBOUNCE_MS);
  };

  const toggle = (status: Presence) => {
    const next = new Set(filters.status);
    if (next.has(status)) next.delete(status);
    else next.add(status);
    update({ status: next });
  };

  return (
    <div className="flex flex-col gap-6">
      <SummaryTiles summary={summary} />

      <section aria-labelledby="drones-heading" className="flex flex-col gap-3">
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
          <p role="alert" className="rounded-lg border p-4 text-sm text-status-critical">
            Could not load the drones: {error.message}
          </p>
        ) : !drones ? (
          <p className="rounded-lg border p-6 text-center text-sm text-muted-foreground">Loading drones…</p>
        ) : (
          <DroneTable drones={shown} />
        )}
      </section>

      <LiveLogView />
    </div>
  );
}
