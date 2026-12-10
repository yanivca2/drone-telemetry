import { QueryClient } from "@tanstack/react-query";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import type { TelemetryHistory } from "@/lib/api";
import { API_URL } from "@/lib/config";
import type { TelemetryFrame } from "@/lib/live";
import type { FakeLiveServer } from "@/test/fakeLiveServer";
import { testRules } from "@/test/msw/handlers";
import { server as msw } from "@/test/msw/server";
import { renderWithShell } from "@/test/renderWithShell";

import { TelemetryChart, clock } from "./TelemetryChart";

const now = "2026-12-09T10:15:00Z";

/** Serves history points (time, value) for any metric and records each request's query. */
function serveHistory(points: [string, number][] = []) {
  const asked: URLSearchParams[] = [];
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001/telemetry`, ({ request }) => {
      const q = new URL(request.url).searchParams;
      asked.push(q);
      const body: TelemetryHistory = {
        drone_id: "drn-0001", metric: q.get("metric") as TelemetryHistory["metric"], source: "raw", from: q.get("from")!, to: q.get("to")!, bucket_ms: 10_000,
        points: points.map(([t, avg]) => ({ t: `2026-12-09T${t}Z`, avg, max: avg, samples: 1 })),
      };
      return HttpResponse.json(body);
    }),
  );
  return asked;
}

function frame(seq: number, hms: string, temp: number, over: Partial<TelemetryFrame> = {}): TelemetryFrame {
  return {
    drone_id: "drn-0001", boot_id: "b1", seq, timestamp: `2026-12-09T${hms}Z`, location: { lat: 52, lon: 5 },
    battery_pct: 80, signal_dbm: -60, motor_temp_c: temp, status: "FLYING", class: "current", ...over,
  };
}

async function renderChart() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const { live } = renderWithShell(
    <main>
      <TelemetryChart droneId="drn-0001" rules={testRules} />
    </main>,
    client,
  );
  const sub = await subscribed(live);
  let seq = 0;
  // Frames arrive a moment after the history was read: move the (fake) clock on.
  const send = async (f: TelemetryFrame) => {
    vi.setSystemTime(Date.now() + 10);
    await act(async () => {
      live.send({ type: "event", sub, stream: "telemetry", seq: ++seq, data: f });
      await new Promise((r) => setTimeout(r, 20)); // the next animation frame
    });
  };
  return { live, sub, send };
}

async function subscribed(live: FakeLiveServer): Promise<string> {
  let sub = "";
  await waitFor(() => {
    const m = (live.received as { type: string; stream: string; sub: string }[]).find((r) => r.type === "subscribe" && r.stream === "telemetry");
    expect(m).toBeDefined();
    sub = m!.sub;
  });
  return sub;
}

/** The line's segments, each a list of [x, y] points; a gap starts a new segment. */
function segments(): [number, number][][] {
  const d = document.querySelector(".recharts-line-curve")?.getAttribute("d") ?? "";
  return d
    .split("M")
    .filter(Boolean)
    .map((seg) =>
      seg
        .replace(/Z$/, "")
        .split("L")
        .map((p) => p.split(",").map(Number) as [number, number]),
    );
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(now) });
  // jsdom lays nothing out; the chart needs a size to draw.
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ width: 640, height: 256, top: 0, left: 0, right: 640, bottom: 256, x: 0, y: 0, toJSON: () => ({}) } as DOMRect);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(640);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(256);
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

test("a dashed line marks each threshold of the metric shown, from the server's rules", async () => {
  const asked = serveHistory([["10:14:00", 40]]);
  await renderChart();
  await waitFor(() => expect(document.querySelectorAll(".recharts-reference-line")).toHaveLength(1));
  expect(document.querySelector(".recharts-reference-line line")).toHaveAttribute("stroke-dasharray", "6 4");
  expect(screen.getByRole("list", { name: "Thresholds" })).toHaveTextContent("motor overheat (critical): > 85 °C");
  // The last 15 minutes of temperature, by default.
  expect(asked[0].get("metric")).toBe("motor_temp_c");
  expect(Date.parse(asked[0].get("to")!) - Date.parse(asked[0].get("from")!)).toBe(15 * 60_000);
  expect(await axe(document.body)).toHaveNoViolations();

  // Another tab: its own history and threshold.
  await userEvent.click(screen.getByRole("tab", { name: "Battery" }));
  await waitFor(() => expect(asked.at(-1)!.get("metric")).toBe("battery_pct"));
  expect(screen.getByRole("list", { name: "Thresholds" })).toHaveTextContent("low battery (warning): < 20 %");
  expect(screen.getByRole("figure", { name: "Battery over the last 15 min" })).toBeInTheDocument();
});

test("an offline spell shows as a gap in the line", async () => {
  serveHistory([["10:01:00", 40], ["10:01:10", 41], ["10:05:00", 50], ["10:05:10", 51]]);
  await renderChart();
  await waitFor(() => expect(segments()).toHaveLength(2));
  expect(segments().map((s) => s.length)).toEqual([2, 2]);
});

test("a late frame lands at its timestamp, not at the end", async () => {
  const asked = serveHistory();
  const { send } = await renderChart();
  await screen.findByText("No telemetry in this range");
  expect(asked).toHaveLength(1);
  await send(frame(10, "10:14:00", 40));
  await send(frame(12, "10:14:20", 60));
  await waitFor(() => expect(segments()[0]).toHaveLength(2));
  await send(frame(11, "10:14:10", 50, { class: "history" }));
  await send(frame(11, "10:14:10", 50, { class: "history" })); // the same frame again counts once
  await waitFor(() => expect(segments()[0]).toHaveLength(3));
  const [a, b, c] = segments()[0];
  // In time order, and the late point between its neighbours in value too.
  expect(a[0] < b[0] && b[0] < c[0]).toBe(true);
  expect(b[0] - a[0]).toBeCloseTo(c[0] - b[0], 0);
  expect(a[1] > b[1] && b[1] > c[1]).toBe(true); // higher values sit higher (smaller y)
});

test("longer ranges read history only, and a skip reloads it", async () => {
  const asked = serveHistory([["10:14:00", 40], ["10:14:10", 41]]);
  const { live, sub, send } = await renderChart();
  await waitFor(() => expect(asked).toHaveLength(1));
  const sixHours = screen.getByRole("button", { name: "6 h" });
  await userEvent.click(sixHours);
  expect(sixHours).toHaveAttribute("aria-pressed", "true");
  await waitFor(() => expect(asked).toHaveLength(2));
  expect(Date.parse(asked[1].get("to")!) - Date.parse(asked[1].get("from")!)).toBe(6 * 3_600_000);
  await waitFor(() => expect(segments()[0]).toHaveLength(2));
  await send(frame(10, "10:14:30", 99));
  expect(segments()[0]).toHaveLength(2);
  // The stream lost frames: the history is asked for again.
  act(() => live.send({ type: "skipped", sub, stream: "telemetry", seq: 50, count: 3 }));
  await waitFor(() => expect(asked).toHaveLength(3));
});

test("an empty range says so; a failed load says so, with Retry", async () => {
  let fail = true;
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001/telemetry`, ({ request }) => {
      const q = new URL(request.url).searchParams;
      return fail
        ? HttpResponse.json({ type: "x", title: "Unavailable", status: 503, detail: "the database did not answer" }, { status: 503 })
        : HttpResponse.json({ drone_id: "drn-0001", metric: q.get("metric"), source: "raw", from: q.get("from"), to: q.get("to"), bucket_ms: 10_000, points: [] });
    }),
  );
  await renderChart();
  const failed = await screen.findByRole("alert");
  expect(failed).toHaveTextContent("Could not load the history: the database did not answer");
  fail = false;
  await userEvent.click(within(failed).getByRole("button", { name: "Retry" }));
  expect(await screen.findByText("No telemetry in this range")).toBeInTheDocument();
});

test("hovering the line shows the time and value of the point under the pointer", async () => {
  serveHistory([["10:14:00", 40], ["10:14:10", 45], ["10:14:20", 50]]);
  await renderChart();
  await waitFor(() => expect(segments()[0]).toHaveLength(3));
  const [, middle] = segments()[0];
  fireEvent.mouseMove(document.querySelector(".recharts-wrapper")!, { clientX: middle[0], clientY: middle[1] });
  await waitFor(() => expect(document.querySelector(".recharts-tooltip-wrapper")).toHaveTextContent(clock(Date.parse("2026-12-09T10:14:10Z"), "15m")));
  expect(document.querySelector(".recharts-tooltip-wrapper")).toHaveTextContent("45");
});

test("live frames fold into buckets: one point per bucket, however many frames", async () => {
  serveHistory();
  const { send } = await renderChart();
  await screen.findByText("No telemetry in this range");
  for (let i = 0; i < 20; i++) await send(frame(i, `10:14:${String(i).padStart(2, "0")}`, 40 + i));
  await waitFor(() => expect(segments()[0]).toHaveLength(2));
});

test("the chart waits for its history with a skeleton", async () => {
  msw.use(http.get(`${API_URL}/api/drones/drn-0001/telemetry`, () => new Promise<Response>(() => {})));
  await renderChart();
  expect(await screen.findByLabelText("Loading the history")).toHaveAttribute("aria-busy", "true");
  expect(screen.queryByRole("figure")).not.toBeInTheDocument();
});
