"use client";

import { skipToken, useQuery, useQueryClient } from "@tanstack/react-query";

import { useState } from "react";

import { ApiError, type DroneDetail, type DroneState, api } from "./api";
import type { TelemetryFrame } from "./live";
import { useLiveStream } from "./liveSocket";
import { isNewer } from "./versions";

/** Query keys of one drone: its live state, and the rest of its REST snapshot. */
export const droneKeys = {
  state: (droneId: string) => ["drone", droneId] as const,
  detail: (droneId: string) => ["drone", droneId, "detail"] as const,
};

/** What a drone's snapshot says beside its state: firmware and latest frame. */
export type DroneSnapshot = Pick<DroneDetail, "firmware_ver" | "latest">;

/** The newer of two copies of a drone's state. */
const newer = (have: DroneState | undefined, incoming: DroneState) => (have && !isNewer(incoming.version, have.version) ? have : incoming);

/**
 * One drone's state, live: GET /api/drones/{id}, kept up to date by the
 * fleet stream filtered to that drone, each copy kept only if newer. A
 * resync reloads it. The same request fills useDroneSnapshot.
 */
export function useDroneState(droneId: string) {
  const qc = useQueryClient();
  const key = droneKeys.state(droneId);
  const state = useQuery({
    queryKey: key,
    queryFn: async ({ signal }) => {
      const detail = await api.drone(droneId, signal);
      qc.setQueryData<DroneSnapshot>(droneKeys.detail(droneId), { firmware_ver: detail.firmware_ver, latest: detail.latest });
      return newer(qc.getQueryData<DroneState>(key), detail.drone);
    },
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

/**
 * A drone's firmware and latest frame from its last REST snapshot, which
 * useDroneState loads; undefined until it has.
 */
export function useDroneSnapshot(droneId: string): DroneSnapshot | undefined {
  return useQuery<DroneSnapshot>({
    queryKey: droneKeys.detail(droneId),
    // Filled by useDroneState's request, never fetched on its own.
    queryFn: skipToken,
  }).data;
}

/**
 * A drone's newest frame from the telemetry stream: current and stale
 * frames only, as the server classes them. A history frame (one that
 * arrived late) never replaces it: cards and header show the drone as it
 * is, and only the chart takes late frames. Undefined until a frame comes.
 * Frames the stream skipped may have been the newest, so a skip, resync or
 * reconnect reloads the drone's snapshot, whose latest frame then shows if
 * it is newer (newestFrame).
 */
export function useDroneFrame(droneId: string): TelemetryFrame | undefined {
  const qc = useQueryClient();
  const [frame, setFrame] = useState<TelemetryFrame>();
  const reload = () => void qc.invalidateQueries({ queryKey: droneKeys.state(droneId), exact: true });
  useLiveStream(
    "telemetry",
    { drone_id: droneId },
    {
      onEvent: (raw) => {
        const f = raw as TelemetryFrame;
        if (f.drone_id === droneId && f.class !== "history") setFrame(f);
      },
      onSkipped: reload,
      onResync: reload,
    },
  );
  return frame;
}
