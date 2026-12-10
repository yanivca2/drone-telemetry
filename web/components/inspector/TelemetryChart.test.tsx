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

import { TelemetryChart } from "./TelemetryChart";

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
  expect(screen.getByRole("list", { name: "Legend" })).toHaveTextContent("Motor temperature °CCritical: motor overheat > 85 °C");
  // A light red band covers the side above the threshold: from the line up past the chart's top, where it is clipped.
  const band = document.querySelector(".recharts-reference-area-rect")!;
  expect(band).toHaveAttribute("fill", "var(--status-critical)");
  const lineY = Number(document.querySelector(".recharts-reference-line line")!.getAttribute("y1"));
  expect(Number(band.getAttribute("y")) + Number(band.getAttribute("height"))).toBeCloseTo(lineY, 0);
  expect(Number(band.getAttribute("y"))).toBeLessThan(0);
  // The last 15 minutes of temperature, by default.
  expect(asked[0].get("metric")).toBe("motor_temp_c");
  expect(Date.parse(asked[0].get("to")!) - Date.parse(asked[0].get("from")!)).toBe(15 * 60_000);
  expect(await axe(document.body)).toHaveNoViolations();

  // Another tab: its own history and threshold.
  await userEvent.click(screen.getByRole("tab", { name: "Battery" }));
  await waitFor(() => expect(asked.at(-1)!.get("metric")).toBe("battery_pct"));
  expect(screen.getByRole("list", { name: "Legend" })).toHaveTextContent("Battery %Warning: low battery < 20 %");
  expect(screen.getByRole("figure", { name: "Battery over the last 15 min" })).toBeInTheDocument();
  // A "<" rule's band covers the side below its line, in amber.
  await waitFor(() => expect(document.querySelector(".recharts-reference-area-rect")).toHaveAttribute("fill", "var(--status-warning)"));
  const low = document.querySelector(".recharts-reference-area-rect")!;
  expect(Number(low.getAttribute("y"))).toBeCloseTo(Number(document.querySelector(".recharts-reference-line line")!.getAttribute("y1")), 0);
  expect(Number(low.getAttribute("height"))).toBeGreaterThan(256); // down past the chart's bottom, clipped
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
  const sixHours = within(screen.getByRole("radiogroup", { name: "Range" })).getByRole("radio", { name: "6h" });
  await userEvent.click(sixHours);
  expect(sixHours).toHaveAttribute("aria-checked", "true");
  expect(screen.getByRole("radio", { name: "15m" })).toHaveAttribute("aria-checked", "false");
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
  await waitFor(() => expect(document.querySelector(".recharts-tooltip-wrapper")).toHaveTextContent("10:14:10")); // UTC, as the log view
  expect(document.querySelector(".recharts-tooltip-wrapper")).toHaveTextContent("45");
});

test("live frames fold into buckets: one point per bucket, however many frames", async () => {
  serveHistory();
  const { send } = await renderChart();
  await screen.findByText("No telemetry in this range");
  for (let i = 0; i < 20; i++) await send(frame(i, `10:14:${String(i).padStart(2, "0")}`, 40 + i));
  await waitFor(() => expect(segments()[0]).toHaveLength(2));
});

test("on a phone the metric tabs span the card under the title, and the chart is shorter", async () => {
  serveHistory([["10:14:00", 40]]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  renderWithShell(
    <main>
      <TelemetryChart droneId="drn-0001" rules={testRules} compact />
    </main>,
    client,
  );
  const tabs = await screen.findByRole("tablist", { name: "Metric" });
  expect(tabs).toHaveClass("grid-cols-3");
  await userEvent.click(within(tabs).getByRole("tab", { name: "Signal" }));
  expect(await screen.findByRole("figure", { name: "Signal over the last 15 min" })).toBeInTheDocument();
  expect(screen.getByRole("list", { name: "Legend" })).toHaveTextContent("Signal dBmWarning: weak signal < -100 dBm");
});

test("the chart waits for its history with a skeleton", async () => {
  msw.use(http.get(`${API_URL}/api/drones/drn-0001/telemetry`, () => new Promise<Response>(() => {})));
  await renderChart();
  expect(await screen.findByLabelText("Loading the history")).toHaveAttribute("aria-busy", "true");
  expect(screen.queryByRole("figure")).not.toBeInTheDocument();
});

/** The y coordinates of every point of an SVG path, top of the chart first. */
const ys = (d: string | null | undefined) => [...(d ?? "").matchAll(/(-?[\d.]+),(-?[\d.]+)/g)].map((m) => Number(m[2]));

test("a 60-second peak above the threshold shows on the 24 h chart as the band, with average, minimum and maximum", async () => {
  // 5-minute rollup buckets around 45 °C; in the 09:55 one a minute at 95 °C
  // lifts the average only to 55.
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001/telemetry`, ({ request }) => {
      const q = new URL(request.url).searchParams;
      const long = Date.parse(q.get("to")!) - Date.parse(q.get("from")!) > 6 * 3_600_000;
      const body: TelemetryHistory = {
        drone_id: "drn-0001", metric: "motor_temp_c", source: long ? "rollup" : "raw", from: q.get("from")!, to: q.get("to")!, bucket_ms: long ? 300_000 : 10_000,
        points: ["09:40", "09:45", "09:50", "09:55", "10:00", "10:05", "10:10"].map((hm) =>
          hm === "09:55"
            ? { t: `2026-12-09T${hm}:00Z`, avg: 55, min: 40, max: 95, samples: 300 }
            : { t: `2026-12-09T${hm}:00Z`, avg: 45, min: 40, max: 50, samples: 300 },
        ),
      };
      return HttpResponse.json(body);
    }),
  );
  await renderChart();
  await waitFor(() => expect(segments()[0]?.length).toBeGreaterThan(0));
  // The short ranges draw the line alone.
  expect(document.querySelector(".recharts-area")).toBeNull();

  await userEvent.click(screen.getByRole("radio", { name: "24h" }));
  await waitFor(() => expect(document.querySelector(".recharts-area-area")).not.toBeNull());
  await waitFor(() => expect(segments()[0]).toHaveLength(7));
  const threshold = Number(document.querySelector(".recharts-reference-line line")!.getAttribute("y1"));
  // SVG y grows downwards: the band reaches above the threshold line, the
  // average stays below it.
  expect(Math.min(...ys(document.querySelector(".recharts-area-area")!.getAttribute("d")))).toBeLessThan(threshold);
  expect(Math.min(...segments()[0].map(([, y]) => y))).toBeGreaterThan(threshold);
  expect(screen.getByText("Line: average. Shaded: minimum to maximum.")).toBeInTheDocument();
  expect(await axe(document.body)).toHaveNoViolations();

  const peak = segments()[0][3];
  fireEvent.mouseMove(document.querySelector(".recharts-wrapper")!, { clientX: peak[0], clientY: peak[1] });
  const tip = () => document.querySelector(".recharts-tooltip-wrapper")!;
  await waitFor(() => expect(tip()).toHaveTextContent("09:55"));
  expect(tip()).toHaveTextContent("Average55 °C");
  expect(tip()).toHaveTextContent("Minimum40 °C");
  expect(tip()).toHaveTextContent("Maximum95 °C");
});

test("on 24 h a lone bucket shows as a dot with its band as a whisker; a bucket of old rollup minutes shows the extreme it knows", async () => {
  msw.use(
    http.get(`${API_URL}/api/drones/drn-0001/telemetry`, ({ request }) => {
      const q = new URL(request.url).searchParams;
      const p = (hm: string, avg: number, min: number | undefined, max: number) => ({ t: `2026-12-09T${hm}:00Z`, avg, ...(min === undefined ? {} : { min }), max, samples: 300 });
      const body: TelemetryHistory = {
        drone_id: "drn-0001", metric: "motor_temp_c", source: "rollup", from: q.get("from")!, to: q.get("to")!, bucket_ms: 300_000,
        // 09:05's minutes were stored before the rollup kept temp_min. Then
        // the drone is silent until 10:10, its one bucket peaking at 95 °C.
        points: [p("09:00", 45, 40, 50), p("09:05", 46, undefined, 52), p("09:10", 45, 40, 50), p("10:10", 55, 40, 95)],
      };
      return HttpResponse.json(body);
    }),
  );
  await renderChart();
  await userEvent.click(screen.getByRole("radio", { name: "24h" }));
  await waitFor(() => expect(segments()).toHaveLength(2));
  expect(segments()[1]).toHaveLength(1); // the lone bucket: no line of its own
  expect(document.querySelectorAll(".recharts-line-dots circle")).toHaveLength(1);
  const threshold = Number(document.querySelector(".recharts-reference-line line")!.getAttribute("y1"));
  const whisker = [...document.querySelectorAll(".recharts-errorBar line")].flatMap((l) => [Number(l.getAttribute("y1")), Number(l.getAttribute("y2"))]);
  expect(Math.min(...whisker)).toBeLessThan(threshold);

  const old = segments()[0][1];
  fireEvent.mouseMove(document.querySelector(".recharts-wrapper")!, { clientX: old[0], clientY: old[1] });
  const tip = () => document.querySelector(".recharts-tooltip-wrapper")!;
  await waitFor(() => expect(tip()).toHaveTextContent("09:05"));
  expect(tip()).toHaveTextContent("Average46 °C");
  expect(tip()).toHaveTextContent("Maximum52 °C");
  expect(tip()).not.toHaveTextContent("Minimum");
});
