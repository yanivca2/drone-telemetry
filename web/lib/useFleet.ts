"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { type DroneState, type FleetSummary, api } from "./api";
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
 */
export function useFleet(): {
  drones: Drones | undefined;
  summary: FleetSummary | undefined;
  error: Error | null;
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

  return { drones: drones.data, summary: summary.data, error: drones.error ?? summary.error };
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
