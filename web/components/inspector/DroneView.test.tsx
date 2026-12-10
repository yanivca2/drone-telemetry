import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import type { Alert } from "@/lib/api";
import { API_URL } from "@/lib/config";
import type { TelemetryFrame } from "@/lib/live";
import type { FakeLiveServer } from "@/test/fakeLiveServer";
import { alert } from "@/test/fixtures";
import { testDrones, testRules } from "@/test/msw/handlers";
import { server as msw } from "@/test/msw/server";
import { renderWithShell } from "@/test/renderWithShell";

import { DroneView } from "./DroneView";
import { breaches, newestFrame } from "./MetricCards";

const boot = "6f1c1f5e-0000-4000-8000-000000000001";

function frame(over: Partial<TelemetryFrame> = {}): TelemetryFrame {
  return {
    drone_id: "drn-0001", boot_id: boot, seq: 1, timestamp: "2026-12-09T10:00:29Z", location: { lat: 52.37, lon: 4.89 },
    battery_pct: 80, signal_dbm: -60, motor_temp_c: 40, status: "FLYING", class: "current", ...over,
  };
}

/** Renders the view of droneId and returns a function that streams it frames. */
async function renderView(droneId = "drn-0001") {
  const { live } = renderWithShell(
    <main>
      <DroneView droneId={droneId} />
    </main>,
  );
  const sub = await subscribed(live, "telemetry");
  let seq = 0;
  const send = (f: TelemetryFrame) => act(() => live.send({ type: "event", sub, stream: "telemetry", seq: ++seq, data: f }));
  return { live, send };
}

/** The sub of the view's subscription to stream, once it was made. */
async function subscribed(live: FakeLiveServer, stream: string): Promise<string> {
  let sub = "";
  await waitFor(() => {
    const m = (live.received as { type: string; stream: string; sub: string }[]).find((r) => r.type === "subscribe" && r.stream === stream);
    expect(m).toBeDefined();
    sub = m!.sub;
  });
  return sub;
}

const card = (name: string) => within(screen.getByRole("list", { name: "Metrics" })).getByRole("listitem", { name });

function serveAlerts(alerts: Alert[]) {
  msw.use(http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ alerts, next_cursor: null })));
}

beforeEach(() => {
  // Only Date: timers stay real, so the page's requests and socket work.
  vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-09T10:00:30Z") });
});
afterEach(() => vi.useRealTimers());

describe("Drone Inspector header", () => {
  test("shows presence, last seen, firmware, location and boot from the snapshot", async () => {
    msw.use(
      http.get(`${API_URL}/api/drones/drn-0001`, () =>
        HttpResponse.json({ drone: testDrones[0], firmware_ver: "2.1.0", latest: { ...frame(), drone_id: undefined, class: undefined }, alerts: [] }),
      ),
    );
    await renderView();
    const header = await screen.findByRole("group", { name: "Drone" });
    await waitFor(() => expect(within(header).getByText("2.1.0")).toBeInTheDocument());
    expect(within(header).getByText("Online")).toBeInTheDocument();
    expect(within(header).getByText("30 s ago")).toBeInTheDocument();
    expect(within(header).getByText("52.37000, 4.89000")).toBeInTheDocument();
    expect(within(header).getByText(boot)).toBeInTheDocument();
    // The cards show the snapshot's values until a frame comes.
    expect(card("Battery")).toHaveTextContent("80.0 %");
    expect(card("Flight status")).toHaveTextContent("FLYING");
    expect(await axe(document.body)).toHaveNoViolations();
  });

  test("an Offline drone says so, with when it was last seen", async () => {
    await renderView("drn-0002");
    const header = await screen.findByRole("group", { name: "Drone" });
    await waitFor(() => expect(within(header).getByText("Offline")).toBeInTheDocument());
    expect(within(header).getByText("1 h ago")).toBeInTheDocument();
    // No frame yet: placeholders, not zeros.
    expect(within(header).getAllByText("—")).toHaveLength(2);
    expect(card("Battery")).toHaveTextContent("—");
  });

  test("location and boot follow the live frames", async () => {
    const { send } = await renderView();
    const header = await screen.findByRole("group", { name: "Drone" });
    send(frame({ boot_id: "6f1c1f5e-0000-4000-8000-000000000002", location: { lat: 51.5, lon: 5.1 } }));
    await waitFor(() => expect(within(header).getByText("51.50000, 5.10000")).toBeInTheDocument());
    expect(within(header).getByText("6f1c1f5e-0000-4000-8000-000000000002")).toBeInTheDocument();
  });
  test("before the snapshot answers, a fleet event fills the header; firmware waits", async () => {
    msw.use(http.get(`${API_URL}/api/drones/drn-0001`, () => new Promise<Response>(() => {})));
    const { live } = await renderView();
    const sub = await subscribed(live, "fleet");
    act(() => live.send({ type: "event", sub, stream: "fleet", seq: 1, data: { ...testDrones[0], status: "OFFLINE" } }));
    const header = await screen.findByRole("group", { name: "Drone" });
    expect(within(header).getByText("Offline")).toBeInTheDocument();
    expect(within(header).getAllByText("—")).toHaveLength(3); // firmware, location, boot
  });
});

describe("Drone Inspector metric cards", () => {
  test("a card turns amber or red while its rule is breached", async () => {
    serveAlerts([
      alert("a1"), // motor_overheat, CRITICAL, Active
      alert("a2", { rule: "low_battery", severity: "WARN", status: "ACKNOWLEDGED" }),
      alert("a3", { drone_id: "drn-0002", rule: "weak_signal", severity: "WARN" }), // another drone's
    ]);
    const { live, send } = await renderView();
    send(frame({ motor_temp_c: 92, battery_pct: 15 }));
    await waitFor(() => expect(card("Motor temperature")).toHaveAttribute("data-severity", "CRITICAL"));
    expect(card("Motor temperature")).toHaveTextContent("92.0 °C");
    // Severity in words as well as colour.
    expect(card("Motor temperature")).toHaveTextContent("Critical: motor overheat");
    expect(card("Battery")).toHaveAttribute("data-severity", "WARN");
    expect(card("Battery")).toHaveTextContent("Warning: low battery");
    expect(card("Signal")).not.toHaveAttribute("data-severity");
    expect(card("Signal")).not.toHaveTextContent("Warning");
    // The drone's own alerts are listed, with Acknowledge for the Active one.
    const list = screen.getByRole("list", { name: "Open alerts" });
    expect(within(list).getAllByRole("listitem", { name: /^drn-/ }).map((li) => li.getAttribute("aria-label"))).toEqual(["drn-0001 motor overheat", "drn-0001 low battery"]);
    expect(await axe(document.body)).toHaveNoViolations();
    // Acknowledge goes to the server.
    let acked = "";
    msw.use(
      http.post(`${API_URL}/api/alerts/:id/ack`, ({ params }) => {
        acked = String(params.id);
        return HttpResponse.json(alert("a1", { status: "ACKNOWLEDGED", acknowledged_at: "2026-12-09T10:00:31Z", version: "2026-12-09T10:00:31Z" }));
      }),
    );
    await userEvent.click(within(list).getByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    await waitFor(() => expect(acked).toBe("a1"));
    // A new alert is announced only if it is this drone's.
    const alertsSub = await subscribed(live, "alerts");
    act(() => {
      live.send({ type: "event", sub: alertsSub, stream: "alerts", seq: 1, data: { ...alert("a4", { drone_id: "drn-0002", rule: "weak_signal" }), kind: "alert", event: "opened" } });
      live.send({ type: "event", sub: alertsSub, stream: "alerts", seq: 2, data: { ...alert("a5", { rule: "weak_signal", severity: "WARN" }), kind: "alert", event: "opened" } });
    });
    const announced = screen.getByRole("log", { name: "New alerts" });
    await waitFor(() => expect(announced).toHaveTextContent("New warning alert: drn-0001, weak signal"));
    expect(announced).not.toHaveTextContent("drn-0002");
  });

  test("a value from a stale frame is dimmed, with its age", async () => {
    const { send } = await renderView();
    send(frame({ seq: 2, timestamp: "2026-12-09T09:59:45Z", battery_pct: 70, class: "stale" }));
    await waitFor(() => expect(card("Battery")).toHaveAttribute("data-stale", "true"));
    expect(card("Battery")).toHaveTextContent("70.0 %");
    expect(card("Battery")).toHaveTextContent("Stale · 45 s ago");
    expect(within(card("Battery")).getByText("70.0 %")).toHaveClass("opacity-60");
    // A current frame after it is shown plainly.
    send(frame({ seq: 3, battery_pct: 69 }));
    await waitFor(() => expect(card("Battery")).not.toHaveAttribute("data-stale"));
    expect(card("Battery")).not.toHaveTextContent("Stale");
  });

  test("an Offline drone's stored values are dimmed, with their age, until a current frame", async () => {
    msw.use(
      http.get(`${API_URL}/api/drones/drn-0002`, () =>
        HttpResponse.json({
          drone: testDrones[1], firmware_ver: "1.0.0", alerts: [],
          latest: { ...frame({ drone_id: "drn-0002", seq: 7, timestamp: "2026-12-09T08:00:30Z", battery_pct: 12 }), drone_id: undefined, class: undefined },
        }),
      ),
    );
    const { send } = await renderView("drn-0002");
    await waitFor(() => expect(card("Battery")).toHaveTextContent("12.0 %"));
    expect(card("Battery")).toHaveAttribute("data-stale", "true");
    expect(card("Battery")).toHaveTextContent("Offline · 2 h ago");
    expect(within(card("Battery")).getByText("12.0 %")).toHaveClass("opacity-60");
    expect(await axe(document.body)).toHaveNoViolations();
    // A stale frame keeps them dimmed, as stale.
    send(frame({ drone_id: "drn-0002", seq: 8, timestamp: "2026-12-09T10:00:00Z", battery_pct: 13, class: "stale" }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("Stale · 30 s ago"));
    // A current frame shows plainly, before the drone is Online again.
    send(frame({ drone_id: "drn-0002", seq: 9, battery_pct: 14 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("14.0 %"));
    expect(card("Battery")).not.toHaveAttribute("data-stale");
    expect(card("Battery")).not.toHaveTextContent("ago");
  });

  test("cards dim when the drone goes Offline, and recover on its next current frame", async () => {
    const { live, send } = await renderView();
    send(frame({ seq: 5, battery_pct: 80 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0 %"));
    expect(card("Battery")).not.toHaveAttribute("data-stale");
    const fleet = await subscribed(live, "fleet");
    const status = (seq: number, s: "ONLINE" | "OFFLINE") =>
      act(() => live.send({ type: "event", sub: fleet, stream: "fleet", seq, data: { ...testDrones[0], status: s, version: `2026-12-09T10:00:3${seq}Z` } }));
    status(1, "OFFLINE");
    // The last frame, current when it came, is now an old value.
    await waitFor(() => expect(card("Battery")).toHaveAttribute("data-stale", "true"));
    expect(card("Battery")).toHaveTextContent("Offline · just now");
    expect(within(card("Battery")).getByText("80.0 %")).toHaveClass("opacity-60");
    expect(await axe(document.body)).toHaveNoViolations();
    // Other updates while Offline keep it so: a fleet event of the same
    // status, and an alert.
    status(2, "OFFLINE");
    const alerts = await subscribed(live, "alerts");
    act(() => live.send({ type: "event", sub: alerts, stream: "alerts", seq: 1, data: { ...alert("a9", { rule: "weak_signal", severity: "WARN" }), kind: "alert", event: "opened" } }));
    await waitFor(() => expect(card("Signal")).toHaveAttribute("data-severity", "WARN"));
    expect(card("Battery")).toHaveAttribute("data-stale", "true");
    send(frame({ seq: 6, battery_pct: 79 }));
    await waitFor(() => expect(card("Battery")).not.toHaveAttribute("data-stale"));
    expect(card("Battery")).toHaveTextContent("79.0 %");
    status(5, "ONLINE");
    const header = screen.getByRole("group", { name: "Drone" });
    await waitFor(() => expect(within(header).getByText("Online")).toBeInTheDocument());
    status(6, "OFFLINE");
    await waitFor(() => expect(card("Battery")).toHaveAttribute("data-stale", "true"));
  });

  test("while Offline, a reloaded snapshot newer than the live frame is dimmed", async () => {
    let loads = 0;
    msw.use(
      http.get(`${API_URL}/api/drones/drn-0002`, () => {
        loads++;
        const latest = loads === 1 ? null : { ...frame({ drone_id: "drn-0002", seq: 9, battery_pct: 55 }), drone_id: undefined, class: undefined };
        return HttpResponse.json({ drone: testDrones[1], firmware_ver: "1.0.0", latest, alerts: [] });
      }),
    );
    const { live, send } = await renderView("drn-0002");
    send(frame({ drone_id: "drn-0002", seq: 5, battery_pct: 80 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0 %"));
    expect(card("Battery")).not.toHaveAttribute("data-stale");
    const sub = await subscribed(live, "telemetry");
    act(() => live.send({ type: "skipped", sub, stream: "telemetry", seq: 10, count: 3 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("55.0 %"));
    expect(card("Battery")).toHaveAttribute("data-stale", "true");
    expect(card("Battery")).toHaveTextContent("Offline · ");
  });

  test("a history frame never changes a card or the header", async () => {
    const { live, send } = await renderView();
    const header = await screen.findByRole("group", { name: "Drone" });
    send(frame({ seq: 5, battery_pct: 80 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0 %"));
    send(frame({ seq: 4, timestamp: "2026-12-09T10:00:28Z", battery_pct: 10, location: { lat: 50, lon: 3 }, status: "LANDING", class: "history" }));
    // Another drone's frame, should one arrive, is ignored too.
    send(frame({ drone_id: "drn-0002", seq: 9, battery_pct: 11, location: { lat: 51, lon: 4 } }));
    // A barrier that changes no card: a fleet event on the same socket,
    // handled after the frames before it.
    const fleet = await subscribed(live, "fleet");
    act(() => live.send({ type: "event", sub: fleet, stream: "fleet", seq: 99, data: { ...testDrones[0], status: "OFFLINE", version: "2026-12-09T10:00:31Z" } }));
    await waitFor(() => expect(within(header).getByText("Offline")).toBeInTheDocument());
    expect(card("Battery")).toHaveTextContent("80.0 %");
    expect(card("Flight status")).toHaveTextContent("FLYING");
    expect(within(header).getByText("52.37000, 4.89000")).toBeInTheDocument();
  });

  test("a skip or resync reloads the snapshot, whose newer frame then shows", async () => {
    let loads = 0;
    msw.use(
      http.get(`${API_URL}/api/drones/drn-0001`, () => {
        loads++;
        const latest = loads === 1 ? null : { ...frame({ seq: 9, battery_pct: 55 }), drone_id: undefined, class: undefined };
        return HttpResponse.json({ drone: testDrones[0], firmware_ver: "1.0.0", latest, alerts: [] });
      }),
    );
    const { live, send } = await renderView();
    send(frame({ seq: 5, battery_pct: 80 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0 %"));
    const sub = await subscribed(live, "telemetry");
    act(() => live.send({ type: "skipped", sub, stream: "telemetry", seq: 10, count: 4 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("55.0 %"));
    act(() => live.send({ type: "resync", sub, stream: "telemetry", seq: 11 }));
    await waitFor(() => expect(loads).toBe(3));
  });
});

test("alerts that fail to load say so, with Retry", async () => {
  let fail = true;
  msw.use(
    http.get(`${API_URL}/api/alerts`, () =>
      fail ? HttpResponse.json({ type: "x", title: "Unavailable", status: 503 }, { status: 503 }) : HttpResponse.json({ alerts: [alert("a1")], next_cursor: null }),
    ),
  );
  await renderView();
  const failed = await screen.findByText(/Could not load the alerts/, {}, { timeout: 10_000 });
  fail = false;
  await userEvent.click(within(failed).getByRole("button", { name: "Retry" }));
  expect(await screen.findByRole("list", { name: "Open alerts" })).toBeInTheDocument();
}, 15_000);

test("alert rules that fail to load say so, with Retry", async () => {
  let fail = true;
  msw.use(
    http.get(`${API_URL}/api/alert-rules`, () =>
      fail ? HttpResponse.json({ type: "x", title: "Unavailable", status: 503 }, { status: 503 }) : HttpResponse.json({ rules: testRules }),
    ),
  );
  await renderView();
  const failed = await screen.findByText(/Could not load the alert rules/, {}, { timeout: 10_000 });
  fail = false;
  await userEvent.click(within(failed).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(screen.queryByText(/Could not load the alert rules/)).not.toBeInTheDocument());
}, 15_000);

test("newestFrame takes the newer of the live frame and the snapshot", () => {
  const live = frame({ seq: 5 });
  expect(newestFrame(undefined, null)).toBeUndefined();
  expect(newestFrame(live, null)).toBe(live);
  const snap = frame({ seq: 4 });
  expect(newestFrame(undefined, snap)).toBe(snap);
  expect(newestFrame(live, snap)).toBe(live); // same boot: by seq
  expect(newestFrame(live, frame({ seq: 6 }))?.seq).toBe(6);
  expect(newestFrame(live, { ...live })).toBe(live); // a tie: live
  const rebooted = frame({ boot_id: "b2", seq: 1, timestamp: "2026-12-09T10:00:40Z" });
  expect(newestFrame(live, rebooted)).toBe(rebooted); // another boot: by time
  expect(newestFrame(rebooted, live)).toBe(rebooted);
});

test("breaches picks the most severe open alert per metric, and needs the rules", () => {
  const warn = alert("w", { rule: "low_battery", severity: "WARN" });
  const crit = alert("c", { rule: "low_battery", severity: "CRITICAL" });
  const resolved = alert("r", { rule: "motor_overheat", status: "RESOLVED" });
  expect(breaches([warn, crit], testRules).get("battery_pct")).toBe(crit);
  expect(breaches([crit, warn], testRules).get("battery_pct")).toBe(crit);
  expect(breaches([resolved], testRules).size).toBe(0);
  expect(breaches([warn, alert("u", { rule: "unknown_rule" })], undefined).size).toBe(0);
});
