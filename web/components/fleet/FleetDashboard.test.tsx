import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { API_URL } from "@/lib/config";
import { alert } from "@/test/fixtures";
import { testDrones, testSummary } from "@/test/msw/handlers";
import { server as msw } from "@/test/msw/server";
import { location, router } from "@/test/navigation";
import { renderWithShell } from "@/test/renderWithShell";
import { setViewportWidth } from "@/test/viewport";

import { FleetDashboard } from "./FleetDashboard";

beforeEach(() => {
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1024);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(600);
});

const rowIds = () =>
  within(screen.getByRole("table", { name: "Drones" }))
    .getAllByRole("link")
    .map((a) => a.textContent);

describe("FleetDashboard", () => {
  test("shows the counts and every drone from the snapshot", async () => {
    renderWithShell(<FleetDashboard />);
    expect(await screen.findByText("drn-0001")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("region", { name: "Fleet summary" })).toHaveTextContent("Online1/ 3Offline1Open alerts0Low battery (< 20 %)1"));
    expect(rowIds()).toEqual(["drn-0001", "drn-0002", "drn-0003"]);
    expect(screen.getByText("3 of 3")).toBeInTheDocument();
  });

  test("shows the alert feed beside the drone list", async () => {
    renderWithShell(<FleetDashboard />);
    expect(await screen.findByRole("heading", { name: /Alerts/ })).toBeInTheDocument();
    expect(await screen.findByText("No open alerts")).toBeInTheDocument();
  });

  test("acknowledges an alert from the feed, and the table shows each drone's alert type", async () => {
    let acked = "";
    msw.use(
      http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ alerts: [alert("6f1c1f5e-0000-4000-8000-0000000000a1")], next_cursor: null })),
      http.get(`${API_URL}/api/drones`, () => HttpResponse.json({ drones: [{ ...testDrones[0], open_alerts: 1, worst_severity: "CRITICAL" }, testDrones[1]], next_cursor: null })),
      http.post(`${API_URL}/api/alerts/:id/ack`, ({ params }) => {
        acked = String(params.id);
        return HttpResponse.json(alert(acked, { status: "ACKNOWLEDGED", acknowledged_at: "2026-12-09T10:05:00Z", version: "2026-12-09T10:05:00Z" }));
      }),
    );
    renderWithShell(<FleetDashboard />);
    const row = (await within(await screen.findByRole("table", { name: "Drones" })).findByRole("link", { name: "drn-0001" })).closest("tr")!;
    await waitFor(() => expect(row).toHaveTextContent("Overheat"));
    await waitFor(() => expect(screen.getByRole("region", { name: "Fleet summary" })).toHaveTextContent("Open alerts11 critical · 0 warning"));
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    await waitFor(() => expect(acked).toBe("6f1c1f5e-0000-4000-8000-0000000000a1"));
  });

  test("the Open alerts card, its breakdown and the alert panel count the same feed, whatever the fleet summary says", async () => {
    // The summary (refreshed once a second over the fleet stream) is behind: it still counts 5.
    msw.use(
      http.get(`${API_URL}/api/fleet/summary`, () => HttpResponse.json({ ...testSummary, open_alerts: 5, unacknowledged_alerts: 5 })),
      http.get(`${API_URL}/api/alerts`, () =>
        HttpResponse.json({
          alerts: [alert("6f1c1f5e-0000-4000-8000-0000000000a1"), alert("6f1c1f5e-0000-4000-8000-0000000000a2", { rule: "low_battery", severity: "WARN", drone_id: "drn-0002" })],
          next_cursor: null,
        }),
      ),
    );
    const { live } = renderWithShell(<FleetDashboard />);
    const kpi = () => screen.getByRole("region", { name: "Fleet summary" }).textContent ?? "";
    const panel = () => screen.getByRole("heading", { name: "Alerts" }).parentElement?.textContent ?? "";
    await waitFor(() => expect(kpi()).toContain("Open alerts21 critical · 1 warning"));
    expect(panel()).toContain("2 open");
    expect(screen.getAllByRole("listitem", { name: /^drn-/ })).toHaveLength(2);

    // An alert resolves on the stream: every count moves together, at once.
    const subscription = () => live.received.find((m) => (m as { stream?: string }).stream === "alerts") as { sub: string } | undefined;
    await waitFor(() => expect(subscription()).toBeDefined());
    const sub = subscription()!;
    live.send({ type: "event", sub: sub.sub, stream: "alerts", seq: 1, data: { ...alert("6f1c1f5e-0000-4000-8000-0000000000a2", { rule: "low_battery", severity: "WARN", drone_id: "drn-0002", status: "RESOLVED", resolved_at: "2026-12-09T10:05:00Z", version: "2026-12-09T10:05:00Z" }), kind: "alert", event: "resolved" } });
    await waitFor(() => expect(kpi()).toContain("Open alerts11 critical · 0 warning"));
    expect(panel()).toContain("1 open");
  });

  test("applies the filters in the URL: the table shows the drones, the badge the filter, the card is pressed", async () => {
    location.searchParams = new URLSearchParams("status=offline&q=0002");
    renderWithShell(<FleetDashboard />);
    await screen.findByText("drn-0002");
    expect(rowIds()).toEqual(["drn-0002"]);
    expect(screen.getByRole("button", { name: /^Offline/ })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: /^Online/ })).toHaveAttribute("aria-pressed", "false");
    expect(screen.getByRole("button", { name: "Clear filter: Offline" })).toBeInTheDocument();
    expect(screen.getByRole("searchbox", { name: "Filter by drone ID" })).toHaveValue("0002");
    expect(screen.getByText("1 of 3")).toBeInTheDocument();
  });

  test("says when the filters match nothing", async () => {
    location.searchParams = new URLSearchParams("has_alert=true");
    renderWithShell(<FleetDashboard />);
    expect(await screen.findByText("No drones match.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /^Open alerts/ })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("Filtering")).toBeInTheDocument();
  });

  test("the KPI cards filter the table and write the URL, keeping its other parts; a badge clears a filter", async () => {
    const user = userEvent.setup();
    location.pathname = "/";
    location.searchParams = new URLSearchParams("other=1");
    const { rerender } = renderWithShell(<FleetDashboard />);
    await screen.findByText("drn-0001");

    await user.click(screen.getByRole("button", { name: /^Offline/ }));
    expect(router.replace).toHaveBeenLastCalledWith("/?other=1&status=offline", { scroll: false });
    location.searchParams = new URLSearchParams("other=1&status=offline");
    rerender(<FleetDashboard />);
    expect(rowIds()).toEqual(["drn-0002"]);
    await user.click(screen.getByRole("button", { name: /^Online/ })); // the other status card replaces it
    expect(router.replace).toHaveBeenLastCalledWith("/?other=1&status=online", { scroll: false });
    await user.click(screen.getByRole("button", { name: /^Offline/ })); // pressed again: off
    expect(router.replace).toHaveBeenLastCalledWith("/?other=1", { scroll: false });
    await user.click(screen.getByRole("button", { name: /^Open alerts/ }));
    expect(router.replace).toHaveBeenLastCalledWith("/?other=1&status=offline&has_alert=true", { scroll: false });
    await user.click(screen.getByRole("button", { name: /^Low battery/ }));
    expect(router.replace).toHaveBeenLastCalledWith("/?other=1&status=offline&low_battery=true", { scroll: false });
    location.searchParams = new URLSearchParams("other=1&status=offline&low_battery=true");
    rerender(<FleetDashboard />);
    expect(rowIds()).toEqual(["drn-0002"]); // offline, at 12 %
    await user.click(screen.getByRole("button", { name: "Clear filter: Low battery" }));
    expect(router.replace).toHaveBeenLastCalledWith("/?other=1&status=offline", { scroll: false });
  });

  test("the ID filter keeps every keystroke and writes the URL once typing pauses", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime, delay: 50 });
      location.pathname = "/";
      const { rerender } = renderWithShell(<FleetDashboard />);
      await screen.findByText("drn-0001");
      const box = screen.getByRole("searchbox", { name: "Filter by drone ID" });
      await user.type(box, "drn-0002");
      expect(box).toHaveValue("drn-0002");
      expect(router.replace).not.toHaveBeenCalled(); // still typing
      await vi.advanceTimersByTimeAsync(300);
      expect(router.replace).toHaveBeenCalledExactlyOnceWith("/?q=drn-0002", { scroll: false });

      // The URL catches up: the text stays. Then the URL changes from
      // elsewhere (back): the text follows it.
      location.searchParams = new URLSearchParams("q=drn-0002");
      rerender(<FleetDashboard />);
      expect(box).toHaveValue("drn-0002");
      location.searchParams = new URLSearchParams("q=drn-01");
      rerender(<FleetDashboard />);
      expect(box).toHaveValue("drn-01");

      // A URL change while a write of ours is pending does not undo the typing.
      await user.type(box, "9");
      location.searchParams = new URLSearchParams("q=other");
      rerender(<FleetDashboard />);
      expect(box).toHaveValue("drn-019");
    } finally {
      vi.useRealTimers();
    }
  });

  test("clearing the last filter leaves a clean URL", async () => {
    const user = userEvent.setup();
    location.pathname = "/";
    location.searchParams = new URLSearchParams("status=unknown");
    renderWithShell(<FleetDashboard />);
    await screen.findByText("drn-0003");
    await user.click(screen.getByRole("button", { name: "Clear filter: Unknown" }));
    expect(router.replace).toHaveBeenLastCalledWith("/", { scroll: false });
  });

  test("shows skeleton rows, then an error with Retry if the drones cannot be loaded; Retry loads them", async () => {
    let down = true;
    msw.use(
      http.get(`${API_URL}/api/drones`, () =>
        down
          ? HttpResponse.json({ type: "x", title: "Database down", status: 503 }, { status: 503 })
          : HttpResponse.json({ drones: testDrones, next_cursor: null }),
      ),
    );
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      renderWithShell(<FleetDashboard />);
      expect(screen.getByLabelText("Loading drones")).toHaveAttribute("aria-busy", "true");
      expect(await axe(document.body)).toHaveNoViolations(); // the skeletons too
      // The query retries three times with backoff (1, 2, 4 s) before it gives up.
      await vi.advanceTimersByTimeAsync(10_000);
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent("Could not load the drones: Database down");
      down = false;
      await userEvent.setup({ advanceTimers: vi.advanceTimersByTime }).click(within(alert).getByRole("button", { name: "Retry" }));
      expect(await screen.findByText("drn-0001", {}, { timeout: 5000 })).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  test("counts that cannot be loaded get their own error and Retry; Retry shows them loading again", async () => {
    let down = true;
    let release = () => {};
    msw.use(
      http.get(`${API_URL}/api/fleet/summary`, async () => {
        if (down) return HttpResponse.json({ type: "x", title: "Summary down", status: 503 }, { status: 503 });
        await new Promise<void>((r) => (release = r));
        return HttpResponse.json(testSummary);
      }),
    );
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      renderWithShell(<FleetDashboard />);
      await vi.advanceTimersByTimeAsync(10_000); // past the query's retries
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent("Could not load the fleet counts: Summary down");
      expect(await screen.findByText("drn-0001")).toBeInTheDocument(); // the drones loaded: no drones error
      // Online and Offline have no count; the open alerts come from the alert feed and the low-battery count from the drones.
      expect(within(screen.getByRole("region", { name: "Fleet summary" })).getAllByText("—")).toHaveLength(2);
      expect(screen.getByRole("button", { name: /^Open alerts/ })).toHaveTextContent(/^Open alerts0$/);
      down = false;
      await userEvent.setup({ advanceTimers: vi.advanceTimersByTime }).click(within(alert).getByRole("button", { name: "Retry" }));
      // The error gives way to the tiles' skeletons while they load again.
      await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
      expect(within(screen.getByRole("region", { name: "Fleet summary" })).getAllByText("Loading")).toHaveLength(2);
      release();
      await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
      expect(screen.getByRole("region", { name: "Fleet summary" })).toHaveTextContent("Online1/ 3");
    } finally {
      vi.useRealTimers();
    }
  });

  describe("on a phone", () => {
    beforeEach(() => setViewportWidth(390));

    test("the alerts, the drones and the logs are tabs; the drones are cards; the KPI cards still filter", async () => {
      const user = userEvent.setup();
      msw.use(http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ alerts: [alert("a1")], next_cursor: null })));
      renderWithShell(
        <main>
          <FleetDashboard />
        </main>,
      );
      const tabs = await screen.findByRole("tablist", { name: "Sections" });
      await waitFor(() => expect(within(tabs).getByRole("tab", { name: "Alerts 1" })).toHaveAttribute("aria-selected", "true"));
      expect(await screen.findByRole("listitem", { name: "drn-0001 motor overheat" })).toBeInTheDocument();
      expect(screen.queryByRole("table")).not.toBeInTheDocument();
      expect(screen.queryByRole("region", { name: "Logs" })).not.toBeInTheDocument(); // only the shown tab is mounted

      await user.click(within(tabs).getByRole("tab", { name: "Drones" }));
      const cards = within(await screen.findByRole("list", { name: "Drones" })).getAllByRole("link");
      expect(cards.map((c) => c.textContent)).toEqual([expect.stringMatching(/^drn-0001Online/), expect.stringMatching(/^drn-0002/), expect.stringMatching(/^drn-0003/)]);
      expect(screen.getByText("3 of 3")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: /^Offline/ })); // a KPI card
      expect(router.replace).toHaveBeenLastCalledWith("/?status=offline", { scroll: false });

      await user.click(within(tabs).getByRole("tab", { name: "Logs" }));
      expect(await screen.findByRole("region", { name: "Logs" })).toBeInTheDocument();
      expect(await axe(document.body)).toHaveNoViolations();
    });
  });

  test("has no accessibility violations", async () => {
    renderWithShell(<FleetDashboard />);
    await screen.findByText("drn-0001");
    await waitFor(() => expect(screen.getByRole("region", { name: "Fleet summary" })).toHaveTextContent("Online1/ 3"));
    expect(await axe(document.body)).toHaveNoViolations();
  });
});
