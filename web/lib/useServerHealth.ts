"use client";

import { useQuery } from "@tanstack/react-query";

import { api } from "./api";
import { HEALTH_POLL_MS } from "./config";

/** The query key of the server's readiness. */
export const healthKey = ["health"] as const;

/**
 * Whether the server reports live data may be delayed: /readyz, asked every
 * HEALTH_POLL_MS and when the tab comes back into focus, answers degraded
 * (the database cannot keep up). A server that does not answer, or answers
 * not ready (starting or shutting down), is not counted here: the connection
 * badge and the error panels show that. The last answer stands until the
 * next one.
 */
export function useDataMayBeDelayed(): boolean {
  const { data } = useQuery({
    queryKey: healthKey,
    queryFn: ({ signal }) => api.health(signal),
    refetchInterval: HEALTH_POLL_MS,
    refetchOnWindowFocus: true,
    staleTime: 0,
    retry: false,
  });
  return data?.status === "degraded";
}
