import { http, HttpResponse, type JsonBodyType } from "msw";
import { describe, expect, test, vi } from "vitest";

import { server as msw } from "@/test/msw/server";

import { ApiClient, ApiError } from "./api";

const BASE = "http://api.test";
const client = new ApiClient(BASE);

describe("ApiClient", () => {
  test("sends the query, leaving out empty values, and returns the body", async () => {
    let asked: URLSearchParams | undefined;
    msw.use(
      http.get(`${BASE}/api/drones`, ({ request }) => {
        asked = new URL(request.url).searchParams;
        return HttpResponse.json({ drones: [], next_cursor: null });
      }),
    );
    expect(await client.drones({ status: "offline", q: "", has_alert: true, cursor: undefined })).toEqual({ drones: [], next_cursor: null });
    expect(Object.fromEntries(asked!)).toEqual({ status: "offline", has_alert: "true" });
  });

  test("follows the cursor through every page", async () => {
    msw.use(
      http.get(`${BASE}/api/drones`, ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        const page = { null: ["a", "b", "p2"], p2: ["c", "p3"], p3: ["d", null] }[String(cursor)]!;
        return HttpResponse.json({ drones: page.slice(0, -1).map((id) => ({ drone_id: id })), next_cursor: page.at(-1) });
      }),
    );
    expect((await client.allDrones()).map((d) => d.drone_id)).toEqual(["a", "b", "c", "d"]);
  });

  test("keeps a drone listed on two pages once, at its newer version", async () => {
    const d = (id: string, version: string, battery: number) => ({ kind: "drone", drone_id: id, status: "ONLINE", open_alerts: 0, battery_pct: battery, version });
    msw.use(
      http.get(`${BASE}/api/drones`, ({ request }) =>
        new URL(request.url).searchParams.get("cursor") === null
          ? HttpResponse.json({ drones: [d("a", "2026-12-09T10:00:01Z", 10), d("b", "2026-12-09T10:00:05Z", 20)], next_cursor: "p2" })
          : HttpResponse.json({ drones: [d("a", "2026-12-09T10:00:02Z", 11), d("b", "2026-12-09T10:00:04Z", 21)], next_cursor: null }),
      ),
    );
    expect((await client.allDrones()).map((x) => `${x.drone_id}:${x.battery_pct}`)).toEqual(["a:11", "b:20"]);
  });

  test("gets the summary and one drone, its ID escaped", async () => {
    msw.use(
      http.get(`${BASE}/api/fleet/summary`, () => HttpResponse.json({ total: 3 })),
      http.get(`${BASE}/api/drones/:id`, ({ params }) => HttpResponse.json({ id: params.id })),
    );
    expect(await client.fleetSummary()).toEqual({ total: 3 });
    expect(await client.drone("drn/1")).toEqual({ id: "drn/1" });
  });

  test("gets stored log lines with the backfill query", async () => {
    let asked: URLSearchParams | undefined;
    msw.use(
      http.get(`${BASE}/api/logs`, ({ request }) => {
        asked = new URL(request.url).searchParams;
        return HttpResponse.json({ lines: [], next_before: null });
      }),
    );
    expect(await client.logs({ drone_id: "drn-0001", severity: "WARN,ERROR", source: "kernel", limit: 200 })).toEqual({ lines: [], next_before: null });
    expect(Object.fromEntries(asked!)).toEqual({ drone_id: "drn-0001", severity: "WARN,ERROR", source: "kernel", limit: "200" });
    await client.logs();
    expect(Object.fromEntries(asked!)).toEqual({});
  });

  test("reads the server's readiness from /readyz, answered 200 or 503", async () => {
    let answer: [number, JsonBodyType] = [200, { status: "ready" }];
    msw.use(http.get(`${BASE}/readyz`, () => HttpResponse.json(answer[1], { status: answer[0] })));
    expect(await client.health()).toEqual({ status: "ready", reasons: undefined });
    answer = [503, { status: "degraded", reasons: ["database unreachable"] }];
    expect(await client.health()).toEqual({ status: "degraded", reasons: ["database unreachable"] });
    answer = [503, { status: "not ready" }];
    expect((await client.health()).status).toBe("not ready");
    answer = [503, { status: "degraded", reasons: ["database unreachable", 7, null] }];
    expect((await client.health()).reasons).toEqual(["database unreachable"]);
    answer = [503, { status: "degraded", reasons: "database unreachable" }];
    expect((await client.health()).reasons).toBeUndefined();
    answer = [502, { title: "Bad gateway" }];
    await expect(client.health()).rejects.toBeInstanceOf(ApiError);
    answer = [200, { status: "fine" }];
    await expect(client.health()).rejects.toThrow("unknown status: fine");
  });

  test("turns an error into an ApiError with the server's problem", async () => {
    msw.use(
      http.get(`${BASE}/api/drones/:id`, () =>
        HttpResponse.json(
          { type: "urn:drone-telemetry:problem:drone-not-found", title: "Drone not found", status: 404, detail: 'no drone "x" has reported' },
          { status: 404, headers: { "Content-Type": "application/problem+json" } },
        ),
      ),
    );
    const err = await client.drone("x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 404, message: 'no drone "x" has reported', problem: { type: "urn:drone-telemetry:problem:drone-not-found" } });
  });

  test("makes up a problem when the error has none", async () => {
    msw.use(
      http.get(`${BASE}/api/fleet/summary`, () => new HttpResponse("upstream down", { status: 502, statusText: "Bad Gateway" })),
      http.get(`${BASE}/api/drones`, () => new HttpResponse("{", { status: 500, headers: { "Content-Type": "application/json" } })),
    );
    await expect(client.fleetSummary()).rejects.toMatchObject({ status: 502, message: "Bad Gateway", problem: { type: "about:blank" } });
    await expect(client.drones()).rejects.toMatchObject({ status: 500, problem: { title: expect.any(String) } });
    // A response with no status text (MSW always gives one, so stub fetch).
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(null, { status: 503, statusText: "" }));
    await expect(client.drone("x")).rejects.toMatchObject({ status: 503, message: "HTTP 503" });
    fetchSpy.mockRestore();
  });

  test("sends a command as JSON with its Idempotency-Key, and lists a drone's commands", async () => {
    let got: { key: string | null; type: string | null; body: unknown; path: string } | undefined;
    let limit: string | null = null;
    msw.use(
      http.post(`${BASE}/api/drones/:id/commands`, async ({ request, params }) => {
        got = { key: request.headers.get("Idempotency-Key"), type: request.headers.get("Content-Type"), body: await request.json(), path: String(params.id) };
        return HttpResponse.json({ command_id: "c1" }, { status: 202 });
      }),
      http.get(`${BASE}/api/drones/:id/commands`, ({ request }) => {
        limit = new URL(request.url).searchParams.get("limit");
        return HttpResponse.json({ commands: [{ command_id: "c1" }] });
      }),
    );
    expect(await client.sendCommand("drn/1", { type: "SET_REPORTING_INTERVAL", params: { interval_ms: 500 } }, "k-1")).toEqual({ command_id: "c1" });
    expect(got).toEqual({ key: "k-1", type: "application/json", body: { type: "SET_REPORTING_INTERVAL", params: { interval_ms: 500 } }, path: "drn/1" });
    expect(await client.droneCommands("drn-0001")).toEqual([{ command_id: "c1" }]);
    expect(limit).toBe("20");
    await client.droneCommands("drn-0001", 5);
    expect(limit).toBe("5");
  });
});
