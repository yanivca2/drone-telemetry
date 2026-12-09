import { QueryClient } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import type { ReactNode } from "react";
import { expect, test } from "vitest";

import { Providers } from "@/components/shell/Providers";
import { installFakeLiveServer } from "@/test/fakeLiveServer";
import { server as msw } from "@/test/msw/server";
import { testDrones } from "@/test/msw/handlers";

import { API_URL, liveSocketUrl } from "./config";
import { useDroneState } from "./useDrone";

test("a drone's state follows the fleet stream, newer copies only, and reloads on a resync", async () => {
  const { server } = installFakeLiveServer(liveSocketUrl());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const wrapper = ({ children }: { children: ReactNode }) => <Providers client={client}>{children}</Providers>;
  let served = testDrones[0];
  let loads = 0;
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001`, () => {
      loads++;
      return HttpResponse.json({ drone: served, firmware_ver: "1.0.0", latest: null, alerts: [] });
    }),
  );
  const { result } = renderHook(() => useDroneState("drn-0001"), { wrapper });
  await waitFor(() => expect(result.current.data?.status).toBe("ONLINE"));
  await waitFor(() => expect(server.received).toEqual([{ type: "subscribe", sub: "s1", stream: "fleet", filter: { drone_id: "drn-0001" } }]));

  let seq = 0;
  const send = (data: unknown) => act(() => server.send({ type: "event", sub: "s1", stream: "fleet", seq: ++seq, data }));
  send({ ...testDrones[0], status: "OFFLINE", version: "2026-12-09T10:00:05Z" });
  await waitFor(() => expect(result.current.data?.status).toBe("OFFLINE"));
  send({ ...testDrones[0], status: "ONLINE", version: "2026-12-09T10:00:01Z" }); // older: ignored
  send({ ...testDrones[1], version: "2026-12-09T10:00:09Z" }); // another drone: ignored
  send({ kind: "summary", total: 3, online: 1, offline: 1, unknown: 1, open_alerts: 0, unacknowledged_alerts: 0, at: "2026-12-09T10:00:09Z" });
  await new Promise((r) => setTimeout(r, 20));
  expect(result.current.data?.status).toBe("OFFLINE");

  // A resync reloads; a snapshot older than what is held does not win.
  served = { ...testDrones[0], status: "ONLINE", version: "2026-12-09T10:00:02Z" };
  act(() => server.send({ type: "resync", sub: "s1", stream: "fleet", seq: ++seq }));
  await waitFor(() => expect(loads).toBe(2));
  expect(result.current.data?.status).toBe("OFFLINE");
});

test("a failed load is retried; a missing drone is not", async () => {
  installFakeLiveServer(liveSocketUrl());
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retryDelay: 1 } } });
  const wrapper = ({ children }: { children: ReactNode }) => <Providers client={client}>{children}</Providers>;
  let loads = 0;
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001`, () =>
      ++loads === 1
        ? HttpResponse.json({ type: "x", title: "Unavailable", status: 503 }, { status: 503 })
        : HttpResponse.json({ drone: testDrones[0], firmware_ver: "1.0.0", latest: null, alerts: [] }),
    ),
  );
  const { result } = renderHook(() => useDroneState("drn-0001"), { wrapper });
  await waitFor(() => expect(result.current.data?.status).toBe("ONLINE"));
  expect(loads).toBe(2);

  const missing = renderHook(() => useDroneState("drn-0999"), { wrapper });
  await waitFor(() => expect(missing.result.current.error).not.toBeNull());
  expect(missing.result.current.failureCount).toBe(1);
});
