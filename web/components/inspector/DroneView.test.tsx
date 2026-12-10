import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import type { Alert } from "@/lib/api";
import { API_URL } from "@/lib/config";
import type { TelemetryFrame } from "@/lib/live";
import type { FakeLiveServer } from "@/test/fakeLiveServer";
import { alert, command } from "@/test/fixtures";
import { testDrones, testRules } from "@/test/msw/handlers";
import { server as msw } from "@/test/msw/server";
import { renderWithShell } from "@/test/renderWithShell";
import { setViewportWidth } from "@/test/viewport";

import { describeAlert } from "./DroneAlerts";
import { DroneDetails, shortBoot } from "./DroneDetails";
import { worstOpen } from "./DroneHeader";
import { DroneView } from "./DroneView";
import { breaches, flightStatusLabel, newestFrame } from "./MetricCards";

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
/** The header's presence badge ("Online · 30 s ago"). */
const presence = (header: HTMLElement) => header.querySelector<HTMLElement>("[data-status]");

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
    expect(within(header).getByRole("heading", { level: 1, name: "drn-0001" })).toHaveClass("font-mono");
    expect(within(header).getByRole("link", { name: "← Back to fleet" })).toHaveAttribute("href", "/");
    expect(presence(header)).toHaveTextContent("Online · 30 s ago");
    expect(presence(header)).toHaveAttribute("data-status", "ONLINE");
    expect(within(header).getByText(boot)).toBeInTheDocument();
    expect(within(header).getByRole("button", { name: "Return to base" })).toBeInTheDocument();
    expect(within(header).queryByText(/Critical|Warning/)).not.toBeInTheDocument(); // no open alert
    // The cards show the snapshot's values until a frame comes; the location is a card now.
    expect(card("Battery")).toHaveTextContent("80.0%");
    expect(within(card("Battery")).getByRole("progressbar", { name: "Battery" })).toHaveAttribute("aria-valuenow", "80");
    expect(card("Flight status")).toHaveTextContent("Flying");
    expect(within(card("Flight status")).getByText("Flying").querySelector("span")).toHaveClass("bg-status-info");
    expect(card("Location")).toHaveTextContent("52.37000, 4.89000");
    expect(card("Signal")).toHaveTextContent("-60 dBmLast seen 30 s ago");
    expect(card("Motor temperature")).toHaveTextContent(/^Motor temperature40.0 °C$/);
    expect(await axe(document.body)).toHaveNoViolations();
  });

  test("the boot ID and the coordinates copy to the clipboard, with a toast", async () => {
    const user = userEvent.setup(); // installs a clipboard
    const { send } = await renderView();
    await screen.findByRole("group", { name: "Drone" });
    send(frame());
    await user.click(await screen.findByRole("button", { name: "Copy boot ID" }));
    expect(await navigator.clipboard.readText()).toBe(boot);
    expect(await screen.findByText("Boot ID copied")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Copy coordinates" }));
    expect(await navigator.clipboard.readText()).toBe("52.37000, 4.89000");
    expect(await screen.findByText("Coordinates copied")).toBeInTheDocument();
  });

  test("Return to base in the header sends the command, which shows in the Commands card", async () => {
    let sent = 0;
    msw.use(
      http.post(`${API_URL}/api/drones/drn-0001/commands`, async ({ request }) => {
        sent++;
        const body = (await request.json()) as { type: string };
        return HttpResponse.json({ ...command("c1"), type: body.type, idempotency_key: request.headers.get("Idempotency-Key") }, { status: 202 });
      }),
    );
    await renderView();
    await screen.findByText("No commands sent yet");
    await userEvent.click(screen.getByRole("button", { name: "Return to base" }));
    await waitFor(() => expect(sent).toBe(1));
    expect(within(screen.getByRole("list", { name: "Commands" })).getByRole("listitem", { name: "Return to base" })).toBeInTheDocument();
    expect(screen.queryByText("No commands sent yet")).not.toBeInTheDocument();
  });

  test("an Offline drone says so, with when it was last seen", async () => {
    await renderView("drn-0002");
    const header = await screen.findByRole("group", { name: "Drone" });
    await waitFor(() => expect(presence(header)).toHaveTextContent("Offline · 1 h ago"));
    // No frame yet: placeholders, not zeros.
    await waitFor(() => expect(within(header).getByText("1.0.0")).toBeInTheDocument());
    expect(within(header).getAllByText("—")).toHaveLength(1); // the boot
    expect(within(header).queryByRole("button", { name: "Copy boot ID" })).not.toBeInTheDocument();
    expect(card("Battery")).toHaveTextContent("—");
    expect(card("Location")).toHaveTextContent("—");
    expect(within(card("Location")).queryByRole("button")).not.toBeInTheDocument();
  });

  test("location and boot follow the live frames", async () => {
    const { send } = await renderView();
    const header = await screen.findByRole("group", { name: "Drone" });
    send(frame({ boot_id: "6f1c1f5e-0000-4000-8000-000000000002", location: { lat: 51.5, lon: 5.1 } }));
    await waitFor(() => expect(card("Location")).toHaveTextContent("51.50000, 5.10000"));
    expect(within(header).getByText("6f1c1f5e-0000-4000-8000-000000000002")).toBeInTheDocument();
  });
  test("before the snapshot answers, a fleet event fills the header; firmware waits", async () => {
    msw.use(http.get(`${API_URL}/api/drones/drn-0001`, () => new Promise<Response>(() => {})));
    const { live } = await renderView();
    const sub = await subscribed(live, "fleet");
    act(() => live.send({ type: "event", sub, stream: "fleet", seq: 1, data: { ...testDrones[0], status: "OFFLINE" } }));
    const header = await screen.findByRole("group", { name: "Drone" });
    expect(presence(header)).toHaveTextContent(/^Offline · /);
    expect(within(header).getAllByText("—")).toHaveLength(2); // firmware, boot
    expect(card("Location")).toHaveTextContent("—");
  });

  test("the worst open alert sits beside the name, with its age", async () => {
    serveAlerts([alert("a1", { rule: "low_battery", severity: "WARN", opened_at: "2026-12-09T09:58:00Z" }), alert("a2", { opened_at: "2026-12-09T09:59:30Z" }), alert("a3", { status: "RESOLVED", opened_at: "2026-12-09T09:00:00Z" })]);
    await renderView();
    const header = await screen.findByRole("group", { name: "Drone" });
    await waitFor(() => expect(within(header).getByText(/^Critical · /)).toHaveTextContent("Critical · Motor overheat · 1 min"));
    expect(within(header).getByText(/^Critical · /)).toHaveAttribute("data-severity", "CRITICAL");
    expect(worstOpen(undefined)).toBeUndefined();
    const older = alert("w1", { severity: "WARN", opened_at: "2026-12-09T09:00:00Z" });
    const newer = alert("w2", { severity: "WARN", opened_at: "2026-12-09T09:30:00Z" });
    expect(worstOpen([newer, older])).toBe(older); // the same severity: the one open longest
    expect(worstOpen([alert("r", { status: "RESOLVED" })])).toBeUndefined();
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
    expect(card("Motor temperature")).toHaveTextContent("▲ critical, 92.0 °C");
    // Severity in words as well as colour, with the threshold crossed.
    expect(card("Motor temperature")).toHaveTextContent("Critical above 85 °C");
    expect(card("Battery")).toHaveAttribute("data-severity", "WARN");
    expect(card("Battery")).toHaveTextContent("Warning below 20 %");
    expect(card("Signal")).not.toHaveAttribute("data-severity");
    expect(card("Signal")).not.toHaveTextContent("Warning");
    // The drone's own alerts are listed, each with its reading, since when, and Acknowledge for the Active one.
    const list = screen.getByRole("list", { name: "Open alerts" });
    expect(within(list).getAllByRole("listitem").map((li) => li.getAttribute("aria-label"))).toEqual(["drn-0001 motor overheat", "drn-0001 low battery"]);
    expect(screen.getByText("2 open")).toBeInTheDocument();
    const block = within(list).getByRole("listitem", { name: "drn-0001 motor overheat" });
    expect(block).toHaveTextContent("CriticalMotor overheat30 s90.0 °C now · peak 91.0 · above 85 °C since 10:00:00Acknowledge");
    const done = within(list).getByRole("listitem", { name: "drn-0001 low battery" });
    expect(done).toHaveTextContent("Acknowledged");
    expect(within(done).queryByRole("button")).not.toBeInTheDocument();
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
    expect(await screen.findByText("Alert acknowledged")).toBeInTheDocument();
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
    expect(card("Battery")).toHaveTextContent("70.0%");
    expect(card("Battery")).toHaveTextContent("Stale · 45 s ago");
    expect(within(card("Battery")).getByText("70.0%")).toHaveClass("opacity-60");
    expect(card("Signal")).not.toHaveTextContent("Last seen"); // a stale value's age says it instead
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
    await waitFor(() => expect(card("Battery")).toHaveTextContent("12.0%"));
    expect(card("Battery")).toHaveAttribute("data-stale", "true");
    expect(card("Battery")).toHaveTextContent("Offline · 2 h ago");
    expect(within(card("Battery")).getByText("12.0%")).toHaveClass("opacity-60");
    expect(await axe(document.body)).toHaveNoViolations();
    // A stale frame keeps them dimmed, as stale.
    send(frame({ drone_id: "drn-0002", seq: 8, timestamp: "2026-12-09T10:00:00Z", battery_pct: 13, class: "stale" }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("Stale · 30 s ago"));
    // A current frame shows plainly, before the drone is Online again.
    send(frame({ drone_id: "drn-0002", seq: 9, battery_pct: 14 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("14.0%"));
    expect(card("Battery")).not.toHaveAttribute("data-stale");
    expect(card("Battery")).not.toHaveTextContent("ago");
  });

  test("cards dim when the drone goes Offline, and recover on its next current frame", async () => {
    const { live, send } = await renderView();
    send(frame({ seq: 5, battery_pct: 80 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0%"));
    expect(card("Battery")).not.toHaveAttribute("data-stale");
    const fleet = await subscribed(live, "fleet");
    const status = (seq: number, s: "ONLINE" | "OFFLINE") =>
      act(() => live.send({ type: "event", sub: fleet, stream: "fleet", seq, data: { ...testDrones[0], status: s, version: `2026-12-09T10:00:3${seq}Z` } }));
    status(1, "OFFLINE");
    // The last frame, current when it came, is now an old value.
    await waitFor(() => expect(card("Battery")).toHaveAttribute("data-stale", "true"));
    expect(card("Battery")).toHaveTextContent("Offline · just now");
    expect(within(card("Battery")).getByText("80.0%")).toHaveClass("opacity-60");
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
    expect(card("Battery")).toHaveTextContent("79.0%");
    status(5, "ONLINE");
    const header = screen.getByRole("group", { name: "Drone" });
    await waitFor(() => expect(presence(header)).toHaveTextContent(/^Online · /));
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
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0%"));
    expect(card("Battery")).not.toHaveAttribute("data-stale");
    const sub = await subscribed(live, "telemetry");
    act(() => live.send({ type: "skipped", sub, stream: "telemetry", seq: 10, count: 3 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("55.0%"));
    expect(card("Battery")).toHaveAttribute("data-stale", "true");
    expect(card("Battery")).toHaveTextContent("Offline · ");
  });

  test("a history frame never changes a card or the header", async () => {
    const { live, send } = await renderView();
    const header = await screen.findByRole("group", { name: "Drone" });
    send(frame({ seq: 5, battery_pct: 80 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0%"));
    send(frame({ seq: 4, timestamp: "2026-12-09T10:00:28Z", battery_pct: 10, location: { lat: 50, lon: 3 }, status: "LANDING", class: "history" }));
    // Another drone's frame, should one arrive, is ignored too.
    send(frame({ drone_id: "drn-0002", seq: 9, battery_pct: 11, location: { lat: 51, lon: 4 } }));
    // A barrier that changes no card: a fleet event on the same socket,
    // handled after the frames before it.
    const fleet = await subscribed(live, "fleet");
    act(() => live.send({ type: "event", sub: fleet, stream: "fleet", seq: 99, data: { ...testDrones[0], status: "OFFLINE", version: "2026-12-09T10:00:31Z" } }));
    await waitFor(() => expect(presence(header)).toHaveTextContent(/^Offline · /));
    expect(card("Battery")).toHaveTextContent("80.0%");
    expect(card("Flight status")).toHaveTextContent("Flying");
    expect(card("Location")).toHaveTextContent("52.37000, 4.89000");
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
    await waitFor(() => expect(card("Battery")).toHaveTextContent("80.0%"));
    const sub = await subscribed(live, "telemetry");
    act(() => live.send({ type: "skipped", sub, stream: "telemetry", seq: 10, count: 4 }));
    await waitFor(() => expect(card("Battery")).toHaveTextContent("55.0%"));
    act(() => live.send({ type: "resync", sub, stream: "telemetry", seq: 11 }));
    await waitFor(() => expect(loads).toBe(3));
  });
});

describe("on a phone", () => {
  beforeEach(() => setViewportWidth(390));

  test("the alerts and chart, the commands with a Details list, and the logs are tabs; Return to base sits in a bottom bar", async () => {
    const user = userEvent.setup();
    let sent = 0;
    msw.use(
      http.get(`${API_URL}/api/drones/drn-0001`, () =>
        HttpResponse.json({ drone: testDrones[0], firmware_ver: "2.1.0", latest: { ...frame(), drone_id: undefined, class: undefined }, alerts: [] }),
      ),
      http.post(`${API_URL}/api/drones/drn-0001/commands`, async ({ request }) => {
        sent++;
        return HttpResponse.json({ ...command("c1"), idempotency_key: request.headers.get("Idempotency-Key") }, { status: 202 });
      }),
    );
    serveAlerts([alert("a1")]);
    await renderView();
    const header = await screen.findByRole("group", { name: "Drone" });
    await waitFor(() => expect(presence(header)).toHaveTextContent("Online · 30 s")); // the short age
    expect(within(header).queryByText(/Firmware/)).not.toBeInTheDocument(); // in the Details list instead
    await waitFor(() => expect(within(header).getByText(/^Critical · /)).toHaveTextContent(/^Critical · Motor overheat$/)); // no age in the badge
    const tabs = screen.getByRole("tablist", { name: "Sections" });
    expect(within(tabs).getByRole("tab", { name: "Overview" })).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("listitem", { name: "drn-0001 motor overheat" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Telemetry" })).toBeInTheDocument();
    expect(screen.getByRole("tablist", { name: "Metric" })).toHaveClass("grid-cols-3");
    expect(screen.queryByRole("heading", { name: "Commands" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Acknowledge drn-0001 motor overheat" })).toHaveClass("w-full");

    // Return to base is always on screen.
    const bar = screen.getByRole("button", { name: "Return to base" });
    expect(bar.parentElement).toHaveClass("fixed");
    await user.click(bar);
    await waitFor(() => expect(sent).toBe(1));

    await user.click(within(tabs).getByRole("tab", { name: "Commands" }));
    expect(await screen.findByRole("heading", { name: "Commands" })).toBeInTheDocument();
    expect(screen.getByText("s")).toBeInTheDocument(); // the unit, short
    const details = screen.getByRole("region", { name: "Details" });
    expect(details).toHaveTextContent("Firmware2.1.0Boot ID6f1c1f5e…000000000001Last seen30 s ago");
    expect(within(details).getByRole("button", { name: "Copy boot ID" })).toBeInTheDocument();
    expect(within(screen.getByRole("list", { name: "Commands" })).getByRole("listitem", { name: "Return to base" })).toBeInTheDocument();

    await user.click(within(tabs).getByRole("tab", { name: "Logs" }));
    expect(await screen.findByRole("region", { name: "Logs" })).toBeInTheDocument();
    expect(await axe(document.body)).toHaveNoViolations();
  });

  test("shortBoot keeps a short ID whole and shortens a long one to its ends", () => {
    expect(shortBoot("abc")).toBe("abc");
    expect(shortBoot("37e503a2-3ddf-4ff8-bcdd-8e30a50a1966")).toBe("37e503a2…8e30a50a1966");
  });

  test("the Details list shows dashes before the drone has reported, and copies the whole boot ID once it has", async () => {
    const user = userEvent.setup(); // installs a clipboard
    const { rerender } = render(<DroneDetails firmware={undefined} frame={undefined} lastSeenAt={undefined} />);
    expect(screen.getByRole("region", { name: "Details" })).toHaveTextContent("Firmware—Boot ID—Last seennever");
    expect(screen.queryByRole("button", { name: "Copy boot ID" })).not.toBeInTheDocument();
    rerender(<DroneDetails firmware="2.1.0" frame={frame()} lastSeenAt="2026-12-09T10:00:00Z" />);
    expect(screen.getByRole("region", { name: "Details" })).toHaveTextContent("Firmware2.1.0Boot ID6f1c1f5e…000000000001Last seen30 s ago");
    await user.click(screen.getByRole("button", { name: "Copy boot ID" }));
    expect(await navigator.clipboard.readText()).toBe(boot);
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

test("describeAlert reads the reading, the peak, and since when the rule is breached", () => {
  expect(describeAlert(alert("a", { last_value: 95, peak_value: 95 }), testRules)).toBe("95.0 °C now, which is also the peak · above 85 °C since 10:00:00");
  expect(describeAlert(alert("a", { last_value: 93.3, peak_value: 95 }), testRules)).toBe("93.3 °C now · peak 95.0 · above 85 °C since 10:00:00");
  expect(describeAlert(alert("a", { rule: "low_battery", last_value: 14, peak_value: 12 }), testRules)).toBe("14.0% now · peak 12.0 · below 20 % since 10:00:00");
  expect(describeAlert(alert("a", { last_value: 95, peak_value: 95 }), undefined)).toBe("95.0 now, which is also the peak · since 10:00:00");
});

test("flightStatusLabel reads a status as a word", () => {
  expect(["FLYING", "RETURNING", "CHARGING", "IDLE", "TAKING_OFF"].map(flightStatusLabel)).toEqual(["Flying", "Returning", "Charging", "Idle", "Taking off"]);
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
