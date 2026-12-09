import { QueryClient } from "@tanstack/react-query";
import { render, renderHook, waitFor } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { Activity, type ReactNode } from "react";
import { describe, expect, test, vi } from "vitest";

import { Providers } from "@/components/shell/Providers";
import { installFakeLiveServer } from "@/test/fakeLiveServer";
import { server as msw } from "@/test/msw/server";

import type { DroneState, FleetSummary } from "./api";
import { API_URL, liveSocketUrl } from "./config";
import { nextFrame, useFleet } from "./useFleet";

const v = (s: number) => `2026-12-09T10:00:${String(s).padStart(2, "0")}Z`;

function drone(id: string, version: number, battery: number): DroneState {
  return { kind: "drone", drone_id: id, status: "ONLINE", battery_pct: battery, open_alerts: 0, version: v(version) };
}

function summary(total: number, at: number): FleetSummary {
  return { kind: "summary", total, online: total, offline: 0, unknown: 0, open_alerts: 0, unacknowledged_alerts: 0, at: v(at) };
}

/** Serves the fleet's REST snapshots; each drones request takes the next of snapshots (or the last). */
function serveSnapshots(snapshots: (() => Promise<DroneState[]> | DroneState[])[], counts = { drones: 0, summary: 0 }) {
  msw.use(
    http.get(`${API_URL}/api/drones`, async ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      const all = await snapshots[Math.min(counts.drones, snapshots.length - 1)]();
      if (cursor === null) counts.drones++;
      // Two pages: the first drone, then the rest.
      return cursor === null && all.length > 1
        ? HttpResponse.json({ drones: all.slice(0, 1), next_cursor: "page2" })
        : HttpResponse.json({ drones: cursor === null ? all : all.slice(1), next_cursor: null });
    }),
    http.get(`${API_URL}/api/fleet/summary`, () => {
      counts.summary++;
      return HttpResponse.json(summary(2, 1));
    }),
  );
  return counts;
}

async function renderFleet(reconcileMs?: number) {
  const { server } = installFakeLiveServer(liveSocketUrl());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const hook = renderHook(() => useFleet(reconcileMs), { wrapper: ({ children }: { children: ReactNode }) => <Providers client={client}>{children}</Providers> });
  await waitFor(() => expect(server.received).toEqual([{ type: "subscribe", sub: "s1", stream: "fleet" }]));
  let seq = 0;
  const send = (data: unknown) => server.send({ type: "event", sub: "s1", stream: "fleet", seq: ++seq, data });
  const resync = () => server.send({ type: "resync", sub: "s1", stream: "fleet", seq: ++seq });
  const gap = () => (seq += 5);
  return { ...hook, send, resync, gap, server };
}

const battery = (drones: ReadonlyMap<string, DroneState> | undefined, id: string) => drones?.get(id)?.battery_pct;

/** A promise the test resolves when it chooses. */
function gate<T>() {
  let open!: (value: T) => void;
  const promise = new Promise<T>((resolve) => (open = resolve));
  return { promise, open };
}

describe("useFleet", () => {
  test("a drone paging missed arrives whole with its next delta", async () => {
    serveSnapshots([() => [drone("drn-0001", 1, 50), drone("drn-0002", 1, 60)]]);
    const { result, send } = await renderFleet();
    await waitFor(() => expect(result.current.drones?.size).toBe(2));
    const missed: DroneState = {
      kind: "drone", drone_id: "drn-0003", status: "ONLINE", flight_status: "FLYING", battery_pct: 70, motor_temp_c: 91.5,
      open_alerts: 1, worst_severity: "CRITICAL", last_seen_at: v(2), version: v(2),
    };
    send({ kind: "drones", drones: [missed] });
    await waitFor(() => expect(result.current.drones?.get("drn-0003")).toEqual(missed));
  });

  test("reloads the list when it holds a different number of drones than the summary's total for too long", async () => {
    // The summary counts 2 drones; the first snapshot has only 1 (paging missed one, and no delta came).
    const counts = serveSnapshots([() => [drone("drn-0001", 1, 50)], () => [drone("drn-0001", 1, 50), drone("drn-0002", 1, 60)]]);
    const { result } = await renderFleet(50);
    await waitFor(() => expect(result.current.drones?.size).toBe(2));
    expect(counts.drones).toBe(2);
    // Once they agree, no more reloads.
    await new Promise((r) => setTimeout(r, 150));
    expect(counts.drones).toBe(2);
  });

  test("keeps reloading while the list still holds fewer drones than the total", async () => {
    const counts = serveSnapshots([() => [drone("drn-0001", 1, 50)], () => [drone("drn-0001", 1, 50)], () => [drone("drn-0001", 1, 50), drone("drn-0002", 1, 60)]]);
    const { result } = await renderFleet(50);
    await waitFor(() => expect(result.current.drones?.size).toBe(2));
    expect(counts.drones).toBe(3);
    expect(counts.summary).toBeGreaterThanOrEqual(3); // the summary reloads with it
  });

  test("never reloads when the list holds more drones than the total", async () => {
    const counts = serveSnapshots([() => [drone("drn-0001", 1, 50), drone("drn-0002", 1, 60), drone("drn-0003", 1, 70)]]);
    const { result } = await renderFleet(50);
    await waitFor(() => expect(result.current.drones?.size).toBe(3));
    await new Promise((r) => setTimeout(r, 200));
    expect(counts.drones).toBe(1);
  });

  test("a difference the stream settles in time does not reload", async () => {
    const counts = serveSnapshots([() => [drone("drn-0001", 1, 50)]]);
    const { result, send } = await renderFleet(200);
    await waitFor(() => expect(result.current.drones?.size).toBe(1));
    send(drone("drn-0002", 2, 60)); // the missed drone's delta comes first
    await waitFor(() => expect(result.current.drones?.size).toBe(2));
    await new Promise((r) => setTimeout(r, 300));
    expect(counts.drones).toBe(1);
  });

  test("loads every page of the snapshot and the counts, then applies newer deltas only", async () => {
    serveSnapshots([() => [drone("drn-0001", 1, 50), drone("drn-0002", 1, 60)]]);
    const { result, send } = await renderFleet();
    await waitFor(() => expect(result.current.drones?.size).toBe(2));
    expect(result.current.summary?.total).toBe(2);

    send({ kind: "drones", drones: [drone("drn-0001", 2, 49), drone("drn-0002", 0, 99)] }); // the second is older
    send(drone("drn-0003", 2, 70));
    await waitFor(() => expect(battery(result.current.drones, "drn-0003")).toBe(70));
    expect(battery(result.current.drones, "drn-0001")).toBe(49);
    expect(battery(result.current.drones, "drn-0002")).toBe(60);

    send(summary(3, 2));
    await waitFor(() => expect(result.current.summary?.total).toBe(3));
    send(summary(9, 1)); // older
    send(drone("drn-0004", 3, 1));
    await waitFor(() => expect(result.current.drones?.has("drn-0004")).toBe(true));
    expect(result.current.summary?.total).toBe(3);
    send({ kind: "something new" }); // ignored
  });

  test("buffers events that arrive before the snapshot, and keeps the newer of each", async () => {
    const snapshot = gate<DroneState[]>();
    serveSnapshots([() => snapshot.promise]);
    const { result, send } = await renderFleet();
    send({ kind: "drones", drones: [drone("drn-0001", 5, 10), drone("drn-0002", 1, 10)] });
    await new Promise((r) => setTimeout(r, 30));
    expect(result.current.drones).toBeUndefined(); // no partial list before the snapshot

    snapshot.open([drone("drn-0001", 3, 50), drone("drn-0002", 3, 50)]);
    await waitFor(() => expect(result.current.drones?.size).toBe(2));
    await waitFor(() => expect(battery(result.current.drones, "drn-0001")).toBe(10)); // the buffered event is newer
    expect(battery(result.current.drones, "drn-0002")).toBe(50); // the snapshot is newer
  });

  test("a late snapshot never overwrites a newer event", async () => {
    const late = gate<DroneState[]>();
    serveSnapshots([() => [drone("drn-0001", 1, 50)], () => late.promise]);
    const { result, send, resync } = await renderFleet();
    await waitFor(() => expect(result.current.drones?.size).toBe(1));

    resync(); // reload: the snapshot request is slow
    send({ kind: "drones", drones: [drone("drn-0001", 9, 5)] });
    await waitFor(() => expect(battery(result.current.drones, "drn-0001")).toBe(5));
    late.open([drone("drn-0001", 4, 40), drone("drn-0002", 4, 40)]); // taken before the event
    await waitFor(() => expect(result.current.drones?.has("drn-0002")).toBe(true));
    expect(battery(result.current.drones, "drn-0001")).toBe(5);
  });

  test("older events still queued behind a resync do not overwrite the reloaded snapshot", async () => {
    const counts = serveSnapshots([() => [drone("drn-0001", 1, 50)], () => [drone("drn-0001", 8, 80)]]);
    const { result, send, resync } = await renderFleet();
    await waitFor(() => expect(result.current.drones?.size).toBe(1));

    // The broker sends the resync ahead of events queued before the drop.
    resync();
    await waitFor(() => expect(battery(result.current.drones, "drn-0001")).toBe(80));
    expect(counts.drones).toBe(2);
    send({ kind: "drones", drones: [drone("drn-0001", 6, 60)] });
    send(drone("drn-0009", 1, 1));
    await waitFor(() => expect(result.current.drones?.has("drn-0009")).toBe(true));
    expect(battery(result.current.drones, "drn-0001")).toBe(80);
  });

  test("a seq gap reloads the snapshot and the counts", async () => {
    const counts = serveSnapshots([() => [drone("drn-0001", 1, 50)]]);
    const { result, send, gap } = await renderFleet();
    await waitFor(() => expect(result.current.drones?.size).toBe(1));
    send(summary(2, 2));
    gap();
    send(summary(2, 3));
    await waitFor(() => expect(counts.drones).toBe(2));
    await waitFor(() => expect(counts.summary).toBe(2));
  });

  test("reports a snapshot that cannot be loaded", async () => {
    msw.use(
      http.get(`${API_URL}/api/drones`, () =>
        HttpResponse.json({ type: "urn:x", title: "Broken", status: 500 }, { status: 500, headers: { "Content-Type": "application/problem+json" } }),
      ),
      http.get(`${API_URL}/api/fleet/summary`, () => HttpResponse.json(summary(0, 1))),
    );
    const { result } = await renderFleet();
    await waitFor(() => expect(result.current.error?.message).toBe("Broken"));
  });

  test("events while the snapshot fails are kept, the newest per drone, for when it loads", async () => {
    const counts = { drones: 0, summary: 0 };
    msw.use(
      http.get(`${API_URL}/api/drones`, () => {
        counts.drones++;
        return counts.drones === 1
          ? HttpResponse.json({ type: "urn:x", title: "Down", status: 503 }, { status: 503 })
          : HttpResponse.json({ drones: [drone("drn-0001", 1, 50)], next_cursor: null });
      }),
      http.get(`${API_URL}/api/fleet/summary`, () => HttpResponse.json(summary(1, 1))),
    );
    const { result, send, resync } = await renderFleet();
    await waitFor(() => expect(result.current.error).not.toBeNull());
    for (let i = 2; i <= 50; i++) send({ kind: "drones", drones: [drone("drn-0001", i, i)] });
    resync(); // reload
    await waitFor(() => expect(battery(result.current.drones, "drn-0001")).toBe(50));
  });

  test("a view shown again after being hidden reloads what it missed", async () => {
    const counts = serveSnapshots([() => [drone("drn-0001", 1, 50)], () => [drone("drn-0001", 7, 70)]]);
    const { server } = installFakeLiveServer(liveSocketUrl());
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    let seen: ReturnType<typeof useFleet> | undefined;
    function Probe() {
      seen = useFleet();
      return null;
    }
    const view = (mode: "visible" | "hidden") => (
      <Providers client={client}>
        <Activity mode={mode}>
          <Probe />
        </Activity>
      </Providers>
    );
    const { rerender } = render(view("visible"));
    await waitFor(() => expect(battery(seen?.drones, "drn-0001")).toBe(50));
    rerender(view("hidden"));
    await waitFor(() => expect(server.received.at(-1)).toEqual({ type: "unsubscribe", sub: "s1" }));
    // drn-0001 changed while hidden; no event reached the view.
    rerender(view("visible"));
    await waitFor(() => expect(battery(seen?.drones, "drn-0001")).toBe(70));
    expect(counts.drones).toBe(2);
  });

  test("applies a burst of deltas in one update per animation frame", async () => {
    serveSnapshots([() => [drone("drn-0001", 1, 50), drone("drn-0002", 1, 50)]]);
    const { result, send } = await renderFleet();
    await waitFor(() => expect(result.current.drones?.size).toBe(2));
    const frames: FrameRequestCallback[] = [];
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));

    send({ kind: "drones", drones: [drone("drn-0001", 2, 40)] });
    send({ kind: "drones", drones: [drone("drn-0001", 3, 30), drone("drn-0002", 2, 20)] });
    send(drone("drn-0002", 3, 10));
    await waitFor(() => expect(frames).toHaveLength(1)); // one frame asked for, however many messages
    await new Promise((r) => setTimeout(r, 30)); // let the other messages arrive
    expect(frames).toHaveLength(1);
    expect(battery(result.current.drones, "drn-0001")).toBe(50); // nothing applied before the frame

    frames[0](0);
    await waitFor(() => expect(battery(result.current.drones, "drn-0001")).toBe(30));
    expect(battery(result.current.drones, "drn-0002")).toBe(10);
    vi.unstubAllGlobals();
  });
});

describe("nextFrame", () => {
  test("falls back to a timer where there is no requestAnimationFrame", async () => {
    vi.stubGlobal("requestAnimationFrame", undefined);
    const fn = vi.fn();
    nextFrame(fn);
    await vi.waitFor(() => expect(fn).toHaveBeenCalledOnce());
    vi.unstubAllGlobals();
  });
});
