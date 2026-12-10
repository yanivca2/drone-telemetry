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
    expect(screen.getByRole("region", { name: "Fleet summary" })).toHaveTextContent("Total3Online1Offline1Open alerts00 unacknowledged");
    expect(rowIds()).toEqual(["drn-0001", "drn-0002", "drn-0003"]);
    expect(screen.getByRole("heading", { name: /Drones/ })).toHaveTextContent("3 shown");
  });

  test("shows the alert feed beside the drone list", async () => {
    renderWithShell(<FleetDashboard />);
    expect(await screen.findByRole("heading", { name: /Alerts/ })).toBeInTheDocument();
    expect(await screen.findByText("No open alerts")).toBeInTheDocument();
  });

  test("acknowledges an alert from the feed", async () => {
    let acked = "";
    msw.use(
      http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ alerts: [alert("6f1c1f5e-0000-4000-8000-0000000000a1")], next_cursor: null })),
      http.post(`${API_URL}/api/alerts/:id/ack`, ({ params }) => {
        acked = String(params.id);
        return HttpResponse.json(alert(acked, { status: "ACKNOWLEDGED", acknowledged_at: "2026-12-09T10:05:00Z", version: "2026-12-09T10:05:00Z" }));
      }),
    );
    renderWithShell(<FleetDashboard />);
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge drn-0001 motor overheat" }));
    await waitFor(() => expect(acked).toBe("6f1c1f5e-0000-4000-8000-0000000000a1"));
  });

  test("applies the filters in the URL", async () => {
    location.searchParams = new URLSearchParams("status=offline,unknown&q=0003");
    renderWithShell(<FleetDashboard />);
    await screen.findByText("drn-0003");
    expect(rowIds()).toEqual(["drn-0003"]);
    expect(screen.getByRole("button", { name: "Offline" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: "Online" })).toHaveAttribute("aria-pressed", "false");
    expect(screen.getByRole("searchbox", { name: "Filter by drone ID" })).toHaveValue("0003");
  });

  test("says when the filters match nothing", async () => {
    location.searchParams = new URLSearchParams("has_alert=true");
    renderWithShell(<FleetDashboard />);
    expect(await screen.findByText("No drones match.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Has alert" })).toHaveAttribute("aria-pressed", "true");
  });

  test("filter controls write the URL, keeping its other parts", async () => {
    const user = userEvent.setup();
    location.pathname = "/";
    location.searchParams = new URLSearchParams("status=online&other=1");
    renderWithShell(<FleetDashboard />);
    await screen.findByText("drn-0001");

    await user.click(screen.getByRole("button", { name: "Offline" }));
    expect(router.replace).toHaveBeenLastCalledWith("/?status=online%2Coffline&other=1", { scroll: false });
    await user.click(screen.getByRole("button", { name: "Online" }));
    expect(router.replace).toHaveBeenLastCalledWith("/?other=1", { scroll: false });
    await user.click(screen.getByRole("button", { name: "Has alert" }));
    expect(router.replace).toHaveBeenLastCalledWith("/?status=online&other=1&has_alert=true", { scroll: false });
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
    await user.click(screen.getByRole("button", { name: "Unknown" }));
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
      expect(within(screen.getByRole("region", { name: "Fleet summary" })).getAllByText("—")).toHaveLength(4);
      down = false;
      await userEvent.setup({ advanceTimers: vi.advanceTimersByTime }).click(within(alert).getByRole("button", { name: "Retry" }));
      // The error gives way to the tiles' skeletons while they load again.
      await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
      expect(within(screen.getByRole("region", { name: "Fleet summary" })).getAllByText("Loading")).toHaveLength(4);
      release();
      await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
      expect(screen.getByRole("region", { name: "Fleet summary" })).toHaveTextContent("Total3");
    } finally {
      vi.useRealTimers();
    }
  });

  test("has no accessibility violations", async () => {
    renderWithShell(<FleetDashboard />);
    await screen.findByText("drn-0001");
    await waitFor(() => expect(screen.getByRole("region", { name: "Fleet summary" })).toHaveTextContent("Total3"));
    expect(await axe(document.body)).toHaveNoViolations();
  });
});
