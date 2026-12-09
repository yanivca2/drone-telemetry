"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";

import { ApiError, type DroneState, api } from "./api";
import { useLiveStream } from "./liveSocket";
import { isNewer } from "./versions";

/** The query key of one drone's state. */
export const droneKeys = { state: (droneId: string) => ["drone", droneId] as const };

/** The newer of two copies of a drone's state. */
const newer = (have: DroneState | undefined, incoming: DroneState) => (have && !isNewer(incoming.version, have.version) ? have : incoming);

/**
 * One drone's state, live: GET /api/drones/{id}, kept up to date by the
 * fleet stream filtered to that drone, each copy kept only if newer. A
 * resync reloads it.
 */
export function useDroneState(droneId: string) {
  const qc = useQueryClient();
  const key = droneKeys.state(droneId);
  const state = useQuery({
    queryKey: key,
    queryFn: async ({ signal }) => newer(qc.getQueryData<DroneState>(key), (await api.drone(droneId, signal)).drone),
    // A drone that has never reported will not by retrying.
    retry: (failures, err) => !(err instanceof ApiError && err.status === 404) && failures < 3,
  });
  useLiveStream(
    "fleet",
    { drone_id: droneId },
    {
      onEvent: (raw) => {
        const d = raw as { kind?: string } & DroneState;
        if (d.kind !== "drone" || d.drone_id !== droneId) return;
        qc.setQueryData<DroneState>(key, (old) => newer(old, d));
      },
      onResync: () => void qc.invalidateQueries({ queryKey: key }),
    },
  );
  return state;
}
