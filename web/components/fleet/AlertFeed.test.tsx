import { QueryClient } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { toast } from "sonner";
import { Activity } from "react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { Providers } from "@/components/shell/Providers";
import type { Alert } from "@/lib/api";
import { API_URL, liveSocketUrl } from "@/lib/config";
import { installFakeLiveServer } from "@/test/fakeLiveServer";
import { alert } from "@/test/fixtures";
import { server as msw } from "@/test/msw/server";

import { AlertFeed, groupAlerts } from "./AlertFeed";

const v = (s: number) => `2026-12-09T10:00:${String(s).padStart(2, "0")}Z`;

/** Serves alerts as the open snapshot, counting requests; ack answers each acknowledge. */
function serve(alerts: () => Alert[], ack?: (id: string) => Promise<Response> | Response) {
  const counts = { alerts: 0, acks: 0 };
  const acked: string[] = [];
  msw.use(
    http.get(`${API_URL}/api/alerts`, () => {
      counts.alerts++;
      return HttpResponse.json({ alerts: alerts(), next_cursor: null });
    }),
    http.post(`${API_URL}/api/alerts/:id/ack`, ({ params }) => {
      counts.acks++;
      acked.push(String(params.id));
      return ack ? ack(String(params.id)) : HttpResponse.json(alert(String(params.id), { status: "ACKNOWLEDGED", acknowledged_at: v(2), version: v(59) }));
    }),
  );
  return { counts, acked };
}

async function renderFeed(fadeMs = 5000) {
  const { server } = installFakeLiveServer(liveSocketUrl());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const feed = (mode: "visible" | "hidden" = "visible") => (
    <Providers client={client}>
      <Activity mode={mode}>
        <AlertFeed fadeMs={fadeMs} />
      </Activity>
    </Providers>
  );
  const view = render(feed());
  const show = (mode: "visible" | "hidden") => view.rerender(feed(mode));
  await waitFor(() => expect(server.received).toEqual([{ type: "subscribe", sub: "s1", stream: "alerts" }]));
  let seq = 0;
  const send = (data: unknown) => server.send({ type: "event", sub: "s1", stream: "alerts", seq: ++seq, data });
  const resync = () => server.send({ type: "resync", sub: "s1", stream: "alerts", seq: ++seq });
  return { ...view, send, resync, show, server };
}

const list = () => screen.getByRole("list", { name: "Open alerts" });
const row = (name: string) => within(list()).getByRole("listitem", { name });
const rows = () => within(list()).getAllByRole("listitem", { name: /^drn-/ });
const groups = () => within(list()).getAllByRole("button", { name: /^[A-Z].* \d+ alerts?$/ }).map((b) => b.getAttribute("aria-label"));
const ackButton = (name: string) => screen.getByRole("button", { name: `Acknowledge ${name}` });

// Toasts live in sonner's module state: clear them between tests.
afterEach(() => toast.dismiss());
const event = (e: string, a: Alert) => ({ ...a, kind: "alert", event: e });

/** A deferred answer the test releases. */
function gate() {
  let open!: (r: Response) => void;
  const promise = new Promise<Response>((resolve) => (open = resolve));
  return { promise, open };
}

describe("AlertFeedView", () => {
  test("groups the open alerts by type, most severe first, each row with its value, peak when different, age and acknowledge", async () => {
    vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-09T10:07:00Z") });
    try {
      serve(() => [
        alert("a1", { severity: "WARN", rule: "low_battery", drone_id: "drn-0003", last_value: 14.5, peak_value: 12, opened_at: v(9) }),
        alert("a2", { drone_id: "drn-0002", last_value: 92.44, peak_value: 95, opened_at: v(1), status: "ACKNOWLEDGED" }),
        alert("a3", { drone_id: "drn-0001", last_value: 95, peak_value: 95, opened_at: "2026-12-09T10:05:00Z" }),
        alert("a4", { severity: "WARN", rule: "weak_signal", drone_id: "drn-0004", last_value: -104, peak_value: -110, opened_at: v(30) }),
      ]);
      await renderFeed();
      await screen.findByRole("list", { name: "Open alerts" });
      expect(screen.getByRole("heading", { name: "Alerts" })).toBeInTheDocument();
      expect(screen.getByText("4 open")).toBeInTheDocument();
      // Groups: critical first, then the warning types by name.
      expect(groups()).toEqual(["Motor overheat 2 alerts", "Low battery 1 alert", "Weak signal 1 alert"]);
      expect(rows().map((li) => li.getAttribute("aria-label"))).toEqual(["drn-0001 motor overheat", "drn-0002 motor overheat", "drn-0003 low battery", "drn-0004 weak signal"]);
      expect(within(list()).getByRole("list", { name: "Motor overheat alerts" })).toBeInTheDocument();

      // The newest is still fresh: no peak, as it equals the value; its age plain.
      const newest = row("drn-0001 motor overheat");
      expect(newest).toHaveTextContent("drn-000195.0 °C2 min");
      expect(newest).not.toHaveTextContent("peak");
      expect(within(newest).getByText("2 min")).not.toHaveClass("text-status-warning");
      expect(within(newest).getByText("95.0 °C")).toHaveClass("text-status-critical");
      expect(within(newest).getByRole("checkbox", { name: "Select drn-0001 motor overheat" })).toBeInTheDocument();
      expect(ackButton("drn-0001 motor overheat")).toBeInTheDocument();
      // Acknowledged: no checkbox, no button, "Acked". Its peak differs from its value.
      const acked = row("drn-0002 motor overheat");
      expect(acked).toHaveAttribute("data-status", "ACKNOWLEDGED");
      expect(acked).toHaveTextContent("92.4 °C · peak 95.0");
      expect(acked).toHaveTextContent("Acked");
      expect(within(acked).queryByRole("button")).not.toBeInTheDocument();
      expect(within(acked).queryByRole("checkbox")).not.toBeInTheDocument();
      // Open for more than 5 minutes: the age is amber.
      const old = row("drn-0003 low battery");
      expect(within(old).getByText("6 min")).toHaveClass("text-status-warning");
      expect(within(old).getByText("14.5%")).toHaveClass("text-status-warning");
      expect(within(old).getByRole("link", { name: "drn-0003" })).toHaveAttribute("href", "/drones/drn-0003");
      expect(within(screen.getByRole("list", { name: "Weak signal alerts" }).closest("li")!).getByText("Warning")).toBeInTheDocument(); // the group's severity badge
    } finally {
      vi.useRealTimers();
    }
  });

  test("acknowledge is one click and optimistic, with a toast once the server has it; the server's answer then stands", async () => {
    const answer = gate();
    serve(() => [alert("a1", { version: v(1) })], () => answer.promise);
    await renderFeed();
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    // At once, before the server answers.
    expect(row("drn-0001 motor overheat")).toHaveTextContent("Acked");
    expect(within(row("drn-0001 motor overheat")).queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByText("Alert acknowledged")).not.toBeInTheDocument();
    answer.open(HttpResponse.json(alert("a1", { status: "ACKNOWLEDGED", acknowledged_at: v(2), version: v(2) })));
    await waitFor(() => expect(row("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACKNOWLEDGED"));
    expect(await screen.findByText("Alert acknowledged")).toBeInTheDocument();
    expect(screen.getByText("drn-0001 motor overheat", { selector: "[data-description]" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Undo" })).not.toBeInTheDocument(); // the API cannot un-acknowledge
  });

  test("Ack all acknowledges a group's active alerts, with one toast", async () => {
    const { acked } = serve(() => [alert("a1", { version: v(1) }), alert("a2", { drone_id: "drn-0002", version: v(1) }), alert("a3", { drone_id: "drn-0003", version: v(1), status: "ACKNOWLEDGED" }), alert("a4", { rule: "low_battery", severity: "WARN", version: v(1) })]);
    await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    expect(screen.getAllByRole("button", { name: /^Ack all/ })).toHaveLength(2);
    await userEvent.click(screen.getByRole("button", { name: "Ack all motor overheat alerts" }));
    await waitFor(() => expect(acked.sort()).toEqual(["a1", "a2"]));
    expect(await screen.findByText("2 alerts acknowledged")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Ack all motor overheat alerts" })).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Ack all low battery alerts" })).toBeInTheDocument();
  });

  test("selecting rows brings up a bar that acknowledges them together; an alert acknowledged meanwhile drops out of the selection", async () => {
    const user = userEvent.setup();
    const { acked } = serve(() => [alert("a1", { version: v(1) }), alert("a2", { drone_id: "drn-0002", version: v(1) }), alert("a3", { drone_id: "drn-0003", version: v(1) })]);
    const { send } = await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    expect(screen.queryByText(/selected/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Select drn-0001 motor overheat" }));
    await user.click(screen.getByRole("checkbox", { name: "Select drn-0002 motor overheat" }));
    await user.click(screen.getByRole("checkbox", { name: "Select drn-0003 motor overheat" }));
    expect(screen.getByText("3 selected")).toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Select drn-0003 motor overheat" })); // unpicked
    expect(screen.getByText("2 selected")).toBeInTheDocument();
    // Someone else acknowledges drn-0002: it leaves the selection.
    send(event("acknowledged", alert("a2", { drone_id: "drn-0002", status: "ACKNOWLEDGED", acknowledged_at: v(3), version: v(3) })));
    await waitFor(() => expect(screen.getByText("1 selected")).toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: "Acknowledge 1" }));
    await waitFor(() => expect(acked).toEqual(["a1"]));
    expect(await screen.findByText("Alert acknowledged")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText(/selected/)).not.toBeInTheDocument());
  });

  test("a group shows every row, newest first; nothing waits behind a Show more", async () => {
    serve(() => Array.from({ length: 8 }, (_, i) => alert(`a${i}`, { drone_id: `drn-000${i}`, opened_at: v(i), version: v(1) })));
    await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    expect(rows()).toHaveLength(8);
    expect(rows()[0]).toHaveAttribute("aria-label", "drn-0007 motor overheat"); // newest first
    expect(rows()[7]).toHaveAttribute("aria-label", "drn-0000 motor overheat");
    expect(screen.queryByRole("button", { name: /more/ })).not.toBeInTheDocument();
  });

  test("groups fold on their own; Collapse all folds them together and Expand all unfolds; a new type starts open", async () => {
    const user = userEvent.setup();
    serve(() => [alert("a1"), alert("a2", { rule: "low_battery", severity: "WARN" })]);
    const { send } = await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    const header = (name: string) => screen.getByRole("button", { name });
    const overheat = header("Motor overheat 1 alert");
    const battery = header("Low battery 1 alert");
    expect(overheat).toHaveAttribute("aria-expanded", "true"); // all open at first
    expect(battery).toHaveAttribute("aria-expanded", "true");

    await user.click(overheat);
    expect(overheat).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("listitem", { name: "drn-0001 motor overheat" })).not.toBeInTheDocument();
    expect(battery).toHaveAttribute("aria-expanded", "true"); // the other group stays open
    expect(screen.getByRole("listitem", { name: "drn-0001 low battery" })).toBeInTheDocument();
    await user.click(overheat);
    expect(screen.getByRole("listitem", { name: "drn-0001 motor overheat" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Collapse all" }));
    expect(overheat).toHaveAttribute("aria-expanded", "false");
    expect(battery).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryAllByRole("listitem", { name: /^drn-/ })).toHaveLength(0);
    expect(screen.getByText("2 open")).toBeInTheDocument(); // the count is not hidden with the rows

    // A type seen for the first time starts open, however the others are folded.
    send(event("opened", alert("a3", { rule: "weak_signal", severity: "WARN", drone_id: "drn-0003" })));
    const signal = await screen.findByRole("button", { name: "Weak signal 1 alert" });
    expect(signal).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("listitem", { name: "drn-0003 weak signal" })).toBeInTheDocument();
    expect(overheat).toHaveAttribute("aria-expanded", "false");

    await user.click(screen.getByRole("button", { name: "Collapse all" })); // one group open is enough to offer it
    expect(signal).toHaveAttribute("aria-expanded", "false");
    await user.click(screen.getByRole("button", { name: "Expand all" }));
    for (const h of [overheat, battery, signal]) expect(h).toHaveAttribute("aria-expanded", "true");
    expect(rows()).toHaveLength(3);
  });

  test("the sort select orders by severity or by age", async () => {
    const user = userEvent.setup();
    serve(() => [
      alert("a1", { opened_at: v(30), version: v(1) }), // critical, newer
      alert("a2", { rule: "low_battery", severity: "WARN", drone_id: "drn-0002", opened_at: v(1), version: v(1) }), // the oldest
      alert("a3", { drone_id: "drn-0003", opened_at: v(10), version: v(1) }),
    ]);
    await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    const select = screen.getByRole("combobox", { name: "Sort alerts" });
    expect(select).toHaveTextContent("Severity");
    expect(groups()).toEqual(["Motor overheat 2 alerts", "Low battery 1 alert"]);
    expect(rows().map((r) => r.getAttribute("aria-label"))).toEqual(["drn-0001 motor overheat", "drn-0003 motor overheat", "drn-0002 low battery"]);

    await user.click(select);
    await user.click(await screen.findByRole("option", { name: "Age" }));
    expect(select).toHaveTextContent("Age");
    expect(groups()).toEqual(["Low battery 1 alert", "Motor overheat 2 alerts"]); // the group with the oldest alert first
    expect(rows().map((r) => r.getAttribute("aria-label"))).toEqual(["drn-0002 low battery", "drn-0003 motor overheat", "drn-0001 motor overheat"]); // oldest first
  });

  test("groupAlerts takes the worst severity in a type and orders groups by severity, then count, then name", () => {
    const groups = groupAlerts(
      [
        alert("a1", { rule: "low_battery", severity: "WARN" }),
        alert("a2", { rule: "low_battery", severity: "CRITICAL" }),
        alert("a3", { rule: "weak_signal", severity: "WARN" }),
        alert("a4", { rule: "gps_degraded", severity: "WARN" }),
        alert("a5", { rule: "motor_overheat", severity: "CRITICAL" }),
      ],
      "severity",
    );
    expect(groups.map((g) => [g.name, g.severity, g.alerts.length])).toEqual([
      ["Low battery", "CRITICAL", 2],
      ["Motor overheat", "CRITICAL", 1],
      ["Gps degraded", "WARN", 1],
      ["Weak signal", "WARN", 1],
    ]);
  });

  test("a failed acknowledge rolls back with a toast whose Retry tries again", async () => {
    let fail = true;
    const { counts } = serve(
      () => [alert("a1", { version: v(1) })],
      () =>
        fail
          ? HttpResponse.json({ type: "urn:x", title: "Unavailable", status: 503, detail: "the server is busy" }, { status: 503, headers: { "Content-Type": "application/problem+json" } })
          : HttpResponse.json(alert("a1", { status: "ACKNOWLEDGED", acknowledged_at: v(2), version: v(2) })),
    );
    await renderFeed();
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    expect(await screen.findByText("Could not acknowledge drn-0001: motor overheat")).toBeInTheDocument();
    expect(row("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACTIVE"); // rolled back
    expect(ackButton("drn-0001 motor overheat")).toBeInTheDocument();

    fail = false;
    fireEvent.click(screen.getByRole("button", { name: "Retry" })); // a plain click: jsdom lacks the pointer capture a pointer press asks for
    await waitFor(() => expect(row("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACKNOWLEDGED"));
    expect(counts.acks).toBe(2);
    expect(await screen.findByText("Alert acknowledged")).toBeInTheDocument();
  });

  test("an alert resolved meanwhile: a toast says so, and the feed reloads", async () => {
    let open = [alert("a1", { version: v(1) })];
    const { counts } = serve(
      () => open,
      () => HttpResponse.json({ type: "urn:drone-telemetry:problem:alert-resolved", title: "Alert resolved", status: 409 }, { status: 409, headers: { "Content-Type": "application/problem+json" } }),
    );
    await renderFeed();
    const button = await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" });
    open = []; // it resolved: the reload no longer has it
    await userEvent.click(button);
    expect(await screen.findByText("Already resolved")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText("No open alerts")).toBeInTheDocument());
    expect(counts.alerts).toBe(2);
    expect(screen.queryByText("Alert acknowledged")).not.toBeInTheDocument();
  });

  test("the stream opens, updates and resolves alerts; a resolved one fades out, a replaced one leaves at once", async () => {
    serve(() => []);
    const { send } = await renderFeed(100);
    expect(await screen.findByText("No open alerts")).toBeInTheDocument();
    send(event("opened", alert("a1", { version: v(1) })));
    send(event("opened", alert("a2", { version: v(1), drone_id: "drn-0002" })));
    await waitFor(() => expect(rows()).toHaveLength(2));
    expect(screen.getByText("New critical alert: drn-0002, motor overheat")).toBeInTheDocument(); // the live region
    send(event("updated", alert("a1", { version: v(2), last_value: 97, peak_value: 97 })));
    await waitFor(() => expect(row("drn-0001 motor overheat")).toHaveTextContent("97.0 °C"));
    expect(row("drn-0001 motor overheat")).not.toHaveTextContent("peak");

    send(event("replaced", alert("a2", { drone_id: "drn-0002" })));
    send(event("resolved", alert("a1", { version: v(3), status: "RESOLVED", resolved_at: v(3) })));
    await waitFor(() => expect(within(list()).queryByRole("listitem", { name: "drn-0002 motor overheat" })).not.toBeInTheDocument());
    expect(row("drn-0001 motor overheat")).toHaveAttribute("data-status", "RESOLVED");
    expect(row("drn-0001 motor overheat")).toHaveTextContent("Resolved");
    expect(row("drn-0001 motor overheat").style.animation).toMatch(/(?=.*alert-fade)(?=.*100ms)/);
    expect(screen.getByText("0 open")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText("No open alerts")).toBeInTheDocument());
  });

  test("events before the snapshot wait for it; a resync reloads it", async () => {
    let release!: () => void;
    const ready = new Promise<void>((r) => (release = r));
    let open = [alert("a1", { version: v(1) })];
    msw.use(
      http.get(`${API_URL}/api/alerts`, async () => {
        await ready;
        return HttpResponse.json({ alerts: open, next_cursor: null });
      }),
    );
    const { send, resync } = await renderFeed();
    send(event("updated", alert("a1", { version: v(2), last_value: 93 })));
    expect(screen.getByLabelText("Loading alerts")).toHaveAttribute("aria-busy", "true");
    release();
    await waitFor(() => expect(row("drn-0001 motor overheat")).toHaveTextContent("93.0 °C")); // the event is newer
    open = [alert("a1", { version: v(4), last_value: 88 }), alert("a2", { drone_id: "drn-0002", version: v(4) })];
    resync();
    await waitFor(() => expect(rows()).toHaveLength(2));
    expect(row("drn-0001 motor overheat")).toHaveTextContent("88.0 °C");
  });

  test("says when the alerts cannot be loaded", async () => {
    msw.use(http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ type: "urn:x", title: "Down", status: 503 }, { status: 503 })));
    await renderFeed();
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the alerts");
  });

  test("Retry reloads after a failed load; a failed refresh keeps the feed and says so", async () => {
    let down = true;
    msw.use(
      http.get(`${API_URL}/api/alerts`, () =>
        down ? HttpResponse.json({ type: "urn:x", title: "Down", status: 503 }, { status: 503 }) : HttpResponse.json({ alerts: [alert("a1")], next_cursor: null }),
      ),
    );
    const { resync } = await renderFeed();
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the alerts");
    down = false;
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("list", { name: "Open alerts" })).toBeInTheDocument();
    down = true;
    resync();
    expect(await screen.findByText("Could not refresh the alerts")).toBeInTheDocument();
    expect(rows()).toHaveLength(1); // the feed stays
    down = false;
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByText("Could not refresh the alerts")).not.toBeInTheDocument());
  });

  test("a resolve that lands while an acknowledge is on its way shows, and fades", async () => {
    const answer = gate();
    serve(() => [alert("a1", { version: v(1) })], () => answer.promise);
    const { send } = await renderFeed(60_000);
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    expect(row("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACKNOWLEDGED");
    send(event("resolved", alert("a1", { version: v(2), status: "RESOLVED", resolved_at: v(2) })));
    await waitFor(() => expect(row("drn-0001 motor overheat")).toHaveAttribute("data-status", "RESOLVED"));
    answer.open(HttpResponse.json({ type: "urn:drone-telemetry:problem:alert-resolved", title: "Alert resolved", status: 409 }, { status: 409 }));
    expect(await screen.findByText("Already resolved")).toBeInTheDocument();
  });

  test("every new alert is announced, each on its own", async () => {
    serve(() => []);
    const { send } = await renderFeed();
    await screen.findByText("No open alerts");
    for (const id of ["a1", "a2", "a3"]) send(event("opened", alert(id, { version: v(1), drone_id: `drn-000${id[1]}` })));
    const log = screen.getByRole("log", { name: "New alerts" });
    await waitFor(() => expect(log.children).toHaveLength(3));
    // The same drone and rule opening again is said again.
    send(event("opened", alert("a4", { version: v(1), drone_id: "drn-0001" })));
    await waitFor(() =>
      expect([...log.children].map((p) => p.textContent)).toEqual([
        "New critical alert: drn-0001, motor overheat",
        "New critical alert: drn-0002, motor overheat",
        "New critical alert: drn-0003, motor overheat",
        "New critical alert: drn-0001, motor overheat",
      ]),
    );
  });

  test("a replaced alert stays gone when a reload asked for before it comes back with it", async () => {
    const snapshot = gate();
    let calls = 0;
    msw.use(
      http.get(`${API_URL}/api/alerts`, async () => {
        calls++;
        if (calls === 1) return HttpResponse.json({ alerts: [alert("a1", { version: v(1) })], next_cursor: null });
        return snapshot.promise;
      }),
    );
    const { send, resync } = await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    resync(); // the reload's snapshot is taken now: it still has a1
    await waitFor(() => expect(calls).toBe(2));
    send(event("replaced", alert("a1")));
    await waitFor(() => expect(screen.getByText("No open alerts")).toBeInTheDocument());
    snapshot.open(HttpResponse.json({ alerts: [alert("a1", { version: v(1) })], next_cursor: null }));
    await new Promise((r) => setTimeout(r, 100));
    expect(screen.getByText("No open alerts")).toBeInTheDocument();
  });

  test("shown again after being hidden, the feed reloads", async () => {
    let open = [alert("a1")];
    msw.use(http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ alerts: open, next_cursor: null })));
    const { show, server } = await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    show("hidden");
    await waitFor(() => expect(server.received.at(-1)).toEqual({ type: "unsubscribe", sub: "s1" }));
    open = []; // resolved while hidden: no event reached the view
    show("visible");
    await waitFor(() => expect(screen.getByText("No open alerts")).toBeInTheDocument());
  });

  test("a resolved alert still leaves after the clock steps back", async () => {
    serve(() => []);
    // A fade long enough that a loaded machine (make check runs three suites side by side) sees the alert before it leaves.
    const { send } = await renderFeed(400);
    await screen.findByText("No open alerts");
    send(event("opened", alert("a1", { version: v(1) })));
    await waitFor(() => expect(rows()).toHaveLength(1));
    const realNow = Date.now.bind(Date);
    let shift = 0;
    const now = vi.spyOn(Date, "now").mockImplementation(() => realNow() - shift);
    send(event("resolved", alert("a1", { version: v(2), status: "RESOLVED" })));
    await waitFor(() => expect(row("drn-0001 motor overheat")).toHaveAttribute("data-status", "RESOLVED"));
    shift = 1000; // when the timer fires, the leave time looks 1 s away again
    await new Promise((r) => setTimeout(r, 150));
    expect(rows()).toHaveLength(1);
    shift = 0;
    await waitFor(() => expect(screen.getByText("No open alerts")).toBeInTheDocument(), { timeout: 3000 });
    now.mockRestore();
  });

  test("has no accessibility violations, with a selection", async () => {
    serve(() => [alert("a1"), alert("a2", { severity: "WARN", rule: "weak_signal", status: "ACKNOWLEDGED" }), alert("a3", { drone_id: "drn-0002" })]);
    const { container } = await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    await userEvent.click(screen.getByRole("checkbox", { name: "Select drn-0002 motor overheat" }));
    expect(await axe(container)).toHaveNoViolations();
  });
});
