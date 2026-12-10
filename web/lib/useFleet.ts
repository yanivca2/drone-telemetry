"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";

import { type DroneState, type FleetSummary, api } from "./api";
import { FLEET_RECONCILE_MS } from "./config";
import { useLiveStream } from "./liveSocket";
import { isNewer, mergeNewer } from "./versions";

/** Query keys of the fleet's snapshots; invalidating ["fleet"] reloads both. */
export const fleetKeys = {
  all: ["fleet"] as const,
  drones: ["fleet", "drones"] as const,
  summary: ["fleet", "summary"] as const,
};

export type Drones = ReadonlyMap<string, DroneState>;

/** A fleet stream message's data. */
type FleetData =
  | { kind: "drones"; drones: DroneState[] }
  | ({ kind: "summary" } & FleetSummary)
  | { kind: "drone" } & DroneState;

const byId = (d: DroneState) => d.drone_id;

/**
 * The whole fleet, live: a REST snapshot of every drone and the counts, kept
 * up to date by the fleet stream (web dashboard design, "Snapshot and stream
 * without races"):
 *
 * 1. Subscribe to the stream, buffering its events.
 * 2. Fetch the snapshot.
 * 3. Apply the buffered events newer than the snapshot, by version.
 * 4. From then on apply events directly, still comparing versions.
 *
 * A snapshot that arrives late is merged by version too, so it never rolls
 * back a newer event; so are older events still queued behind a resync. A
 * resync, a seq gap or a reconnect reloads the snapshot.
 *
 * The drone list pages by a position in its order, so a drone whose alerts
 * change while it loads can come twice (kept once, by version) or be missed.
 * A missed drone's next delta adds it whole: a delta carries every field the
 * list shows. As a safety net, if the list holds a different number of
 * drones than the summary's total for reconcileMs, it reloads.
 */
export function useFleet(reconcileMs: number = FLEET_RECONCILE_MS): {
  drones: Drones | undefined;
  summary: FleetSummary | undefined;
  /** Why the drone list could not be loaded, if it could not. */
  error: Error | null;
  /** Why the summary could not be loaded, if it could not. */
  summaryError: Error | null;
  /** Loads the drones and the summary again, after a failed load: the
   * error clears and they show as loading until the answer comes. */
  refetch: () => void;
} {
  const qc = useQueryClient();
  // Events that came before the first snapshot: the newest per drone, so it
  // stays bounded by the fleet's size however long the snapshot takes.
  const buffer = useRef<Map<string, DroneState>>(new Map());

  const drones = useQuery({
    queryKey: fleetKeys.drones,
    queryFn: async ({ signal }) => {
      const snapshot = await api.allDrones({}, signal);
      // Merged after the wait with the cache as it is now and with the
      // buffered events, keeping the newer of each: events may be newer
      // than the snapshot. The first render already shows the result.
      const buffered = [...buffer.current.values()];
      buffer.current.clear();
      return mergeNewer(mergeNewer(qc.getQueryData<Drones>(fleetKeys.drones), snapshot, byId), buffered, byId);
    },
  });
  const summary = useQuery({
    queryKey: fleetKeys.summary,
    queryFn: async ({ signal }) => {
      const snapshot = await api.fleetSummary(signal);
      return newerSummary(qc.getQueryData<FleetSummary>(fleetKeys.summary), snapshot);
    },
  });

  // Deltas reach the cache once per animation frame, not once per message
  // (web dashboard design, "1,000 rows without lag").
  const frame = useRef<{ pending: Map<string, DroneState>; scheduled: boolean }>({ pending: new Map(), scheduled: false });
  const flush = () => {
    const f = frame.current;
    f.scheduled = false;
    if (f.pending.size === 0) return;
    const incoming = [...f.pending.values()];
    f.pending.clear();
    qc.setQueryData<Drones>(fleetKeys.drones, (old) => mergeNewer(old, incoming, byId));
  };
  useEffect(() => () => frame.current.pending.clear(), []);

  const apply = (incoming: DroneState[]) => {
    if (qc.getQueryData<Drones>(fleetKeys.drones) === undefined) {
      buffer.current = mergeNewer(buffer.current, incoming, byId); // no snapshot yet
      return;
    }
    const f = frame.current;
    f.pending = mergeNewer(f.pending, incoming, byId);
    if (!f.scheduled) {
      f.scheduled = true;
      nextFrame(flush);
    }
  };

  // Shown again after being hidden (Activity), the view was not subscribed
  // meanwhile and missed changes: reload. On the first mount there is
  // nothing to reload yet.
  useEffect(() => {
    if (qc.getQueryData(fleetKeys.drones) !== undefined) void qc.invalidateQueries({ queryKey: fleetKeys.all });
  }, [qc]);

  useLiveStream("fleet", undefined, {
    onEvent: (raw) => {
      const data = raw as FleetData;
      if (data.kind === "drones") apply(data.drones);
      else if (data.kind === "drone") apply([data]);
      else if (data.kind === "summary") qc.setQueryData<FleetSummary>(fleetKeys.summary, (old) => newerSummary(old, data));
    },
    onResync: () => void qc.invalidateQueries({ queryKey: fleetKeys.all }),
  });

  // Armed only while nothing is loading (a reload in flight is never cut
  // short), and again once each of its own reloads is done (round) while
  // the list still holds fewer drones than the total. Drones are never
  // removed, so more than the total cannot be fixed by a reload: that waits
  // for the summary to catch up.
  const held = drones.data?.size;
  const total = summary.data?.total;
  const loading = drones.isFetching || summary.isFetching;
  const [round, setRound] = useState(0);
  useEffect(() => {
    if (loading || held === undefined || total === undefined || held >= total) return;
    const timer = setTimeout(() => {
      void qc.invalidateQueries({ queryKey: fleetKeys.all }).then(() => setRound((r) => r + 1));
    }, reconcileMs);
    return () => clearTimeout(timer);
  }, [held, total, loading, round, reconcileMs, qc]);

  // Retry after a failed load: both calls again.
  const refetch = useCallback(() => void qc.invalidateQueries({ queryKey: fleetKeys.all }), [qc]);
  return { drones: drones.data, summary: summary.data, error: drones.error, summaryError: summary.error, refetch };
}

/** Runs fn before the next repaint (or soon, where there is no rendering). */
export function nextFrame(fn: () => void): void {
  if (typeof requestAnimationFrame === "function") requestAnimationFrame(fn);
  else setTimeout(fn, 16);
}

/** The newer of two summaries, by their time. */
function newerSummary(current: FleetSummary | undefined, incoming: FleetSummary): FleetSummary {
  return current && !isNewer(incoming.at, current.at) ? current : incoming;
}
