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

import { AlertFeed } from "./AlertFeed";

const v = (s: number) => `2026-12-09T10:00:${String(s).padStart(2, "0")}Z`;

/** Serves alerts as the open snapshot, counting requests; ack answers each acknowledge. */
function serve(alerts: () => Alert[], ack?: (id: string) => Promise<Response> | Response) {
  const counts = { alerts: 0, acks: 0 };
  msw.use(
    http.get(`${API_URL}/api/alerts`, () => {
      counts.alerts++;
      return HttpResponse.json({ alerts: alerts(), next_cursor: null });
    }),
    http.post(`${API_URL}/api/alerts/:id/ack`, ({ params }) => {
      counts.acks++;
      return ack ? ack(String(params.id)) : HttpResponse.json({});
    }),
  );
  return counts;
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

const card = (name: string) => within(screen.getByRole("list", { name: "Open alerts" })).getByRole("listitem", { name });
const cards = () => within(screen.getByRole("list", { name: "Open alerts" })).getAllByRole("listitem");

// Toasts live in sonner's module state: clear them between tests.
afterEach(() => toast.dismiss());
const event = (e: string, a: Alert) => ({ ...a, kind: "alert", event: e });

/** A deferred answer the test releases. */
function gate() {
  let open!: (r: Response) => void;
  const promise = new Promise<Response>((resolve) => (open = resolve));
  return { promise, open };
}

describe("AlertFeed", () => {
  test("shows the open alerts, most severe then newest, each with its values and time open", async () => {
    serve(() => [
      alert("a1", { severity: "WARN", rule: "low_battery", drone_id: "drn-0003", last_value: 14.5, peak_value: 12, opened_at: v(9) }),
      alert("a2", { drone_id: "drn-0002", last_value: 92.44, peak_value: 95, opened_at: v(1), status: "ACKNOWLEDGED" }),
      alert("a3", { drone_id: "drn-0001", opened_at: v(5) }),
    ]);
    await renderFeed();
    const list = await screen.findByRole("list", { name: "Open alerts" });
    expect(within(list).getAllByRole("listitem").map((li) => li.getAttribute("aria-label"))).toEqual([
      "drn-0001 motor overheat", "drn-0002 motor overheat", "drn-0003 low battery",
    ]);
    await waitFor(() => expect(card("drn-0002 motor overheat")).toHaveTextContent("Now 92.4 °C · Peak 95.0 °C · Opened"));
    expect(card("drn-0002 motor overheat")).toHaveTextContent(/^Critical.*Acknowledged$/);
    expect(within(card("drn-0002 motor overheat")).queryByRole("button")).not.toBeInTheDocument();
    expect(card("drn-0003 low battery")).toHaveTextContent("Warning");
    expect(card("drn-0003 low battery")).toHaveTextContent("Now 14.5% · Peak 12.0%");
    expect(within(card("drn-0001 motor overheat")).getByRole("link", { name: "drn-0001" })).toHaveAttribute("href", "/drones/drn-0001");
    expect(screen.getByRole("heading", { name: /Alerts/ })).toHaveTextContent("3 open");
  });

  test("acknowledge is one click and optimistic; the server's answer then stands", async () => {
    const answer = gate();
    serve(() => [alert("a1", { version: v(1) })], () => answer.promise);
    await renderFeed();
    const button = await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" });
    await userEvent.click(button);
    // At once, before the server answers.
    expect(card("drn-0001 motor overheat")).toHaveTextContent("Acknowledged");
    expect(within(card("drn-0001 motor overheat")).queryByRole("button")).not.toBeInTheDocument();
    answer.open(HttpResponse.json(alert("a1", { status: "ACKNOWLEDGED", acknowledged_at: v(2), version: v(2) })));
    await waitFor(() => expect(card("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACKNOWLEDGED"));
  });

  test("a failed acknowledge rolls back with a toast whose Retry tries again", async () => {
    let fail = true;
    const counts = serve(
      () => [alert("a1", { version: v(1) })],
      () =>
        fail
          ? HttpResponse.json({ type: "urn:x", title: "Unavailable", status: 503, detail: "the server is busy" }, { status: 503, headers: { "Content-Type": "application/problem+json" } })
          : HttpResponse.json(alert("a1", { status: "ACKNOWLEDGED", acknowledged_at: v(2), version: v(2) })),
    );
    await renderFeed();
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    expect(await screen.findByText("Could not acknowledge drn-0001: motor overheat")).toBeInTheDocument();
    expect(card("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACTIVE"); // rolled back
    expect(within(card("drn-0001 motor overheat")).getByRole("button")).toBeInTheDocument();

    fail = false;
    fireEvent.click(screen.getByRole("button", { name: "Retry" })); // a plain click: jsdom lacks the pointer capture a pointer press asks for
    await waitFor(() => expect(card("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACKNOWLEDGED"));
    expect(counts.acks).toBe(2);
  });

  test("an alert resolved meanwhile: a toast says so, and the feed reloads", async () => {
    let open = [alert("a1", { version: v(1) })];
    const counts = serve(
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
  });

  test("the stream opens, updates and resolves alerts; a resolved one fades out, a replaced one leaves at once", async () => {
    serve(() => []);
    const { send } = await renderFeed(100);
    expect(await screen.findByText("No open alerts")).toBeInTheDocument();
    send(event("opened", alert("a1", { version: v(1) })));
    send(event("opened", alert("a2", { version: v(1), drone_id: "drn-0002" })));
    await waitFor(() => expect(cards()).toHaveLength(2));
    expect(screen.getByText("New critical alert: drn-0002, motor overheat")).toBeInTheDocument(); // the live region
    send(event("updated", alert("a1", { version: v(2), last_value: 97, peak_value: 97 })));
    await waitFor(() => expect(card("drn-0001 motor overheat")).toHaveTextContent("Now 97.0 °C · Peak 97.0 °C"));

    send(event("replaced", alert("a2", { drone_id: "drn-0002" })));
    send(event("resolved", alert("a1", { version: v(3), status: "RESOLVED", resolved_at: v(3) })));
    await waitFor(() => expect(within(screen.getByRole("list", { name: "Open alerts" })).queryByRole("listitem", { name: "drn-0002 motor overheat" })).not.toBeInTheDocument());
    expect(card("drn-0001 motor overheat")).toHaveAttribute("data-status", "RESOLVED");
    expect(card("drn-0001 motor overheat")).toHaveTextContent("Resolved");
    expect(card("drn-0001 motor overheat").style.animation).toMatch(/(?=.*alert-fade)(?=.*100ms)/);
    expect(screen.getByRole("heading", { name: /Alerts/ })).toHaveTextContent("0 open");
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
    await waitFor(() => expect(card("drn-0001 motor overheat")).toHaveTextContent("Now 93.0 °C")); // the event is newer
    open = [alert("a1", { version: v(4), last_value: 88 }), alert("a2", { drone_id: "drn-0002", version: v(4) })];
    resync();
    await waitFor(() => expect(cards()).toHaveLength(2));
    expect(card("drn-0001 motor overheat")).toHaveTextContent("Now 88.0 °C");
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
    expect(cards()).toHaveLength(1); // the feed stays
    down = false;
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByText("Could not refresh the alerts")).not.toBeInTheDocument());
  });

  test("a resolve that lands while an acknowledge is on its way shows, and fades", async () => {
    const answer = gate();
    serve(() => [alert("a1", { version: v(1) })], () => answer.promise);
    const { send } = await renderFeed(60_000);
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    expect(card("drn-0001 motor overheat")).toHaveAttribute("data-status", "ACKNOWLEDGED");
    send(event("resolved", alert("a1", { version: v(2), status: "RESOLVED", resolved_at: v(2) })));
    await waitFor(() => expect(card("drn-0001 motor overheat")).toHaveAttribute("data-status", "RESOLVED"));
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
    const { send } = await renderFeed(50);
    await screen.findByText("No open alerts");
    send(event("opened", alert("a1", { version: v(1) })));
    await waitFor(() => expect(cards()).toHaveLength(1));
    const realNow = Date.now.bind(Date);
    let shift = 0;
    const now = vi.spyOn(Date, "now").mockImplementation(() => realNow() - shift);
    send(event("resolved", alert("a1", { version: v(2), status: "RESOLVED" })));
    await waitFor(() => expect(card("drn-0001 motor overheat")).toHaveAttribute("data-status", "RESOLVED"));
    shift = 1000; // when the timer fires, the leave time looks 1 s away again
    await new Promise((r) => setTimeout(r, 150));
    expect(cards()).toHaveLength(1);
    shift = 0;
    await waitFor(() => expect(screen.getByText("No open alerts")).toBeInTheDocument(), { timeout: 3000 });
    now.mockRestore();
  });

  test("has no accessibility violations", async () => {
    serve(() => [alert("a1"), alert("a2", { severity: "WARN", rule: "weak_signal", status: "ACKNOWLEDGED" })]);
    const { container } = await renderFeed();
    await screen.findByRole("list", { name: "Open alerts" });
    expect(await axe(container)).toHaveNoViolations();
  });
});
