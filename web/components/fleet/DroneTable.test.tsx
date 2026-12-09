import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import type { DroneState } from "@/lib/api";
import { router } from "@/test/navigation";

import { DroneTable } from "./DroneTable";

function fleet(n: number): DroneState[] {
  return Array.from({ length: n }, (_, i) => ({
    kind: "drone" as const,
    drone_id: `drn-${String(i + 1).padStart(4, "0")}`,
    status: "ONLINE" as const,
    battery_pct: 50,
    motor_temp_c: 40,
    open_alerts: 0,
    last_seen_at: new Date(Date.now() - 5000).toISOString(),
    version: "2026-12-09T10:00:00Z",
  }));
}

const dataRows = () => screen.getAllByRole("row").slice(1); // after the header

// jsdom lays nothing out: give every element a 1024 × 600 px client box,
// which the virtualiser measures, so it sees a 600 px tall list.
beforeEach(() => {
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1024);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(600);
});

describe("DroneTable", () => {
  test("keeps only the rows on screen in the DOM, however many drones there are", () => {
    render(<DroneTable drones={fleet(1000)} />);
    const table = screen.getByRole("table", { name: "Drones" });
    expect(table).toHaveAttribute("aria-rowcount", "1001");
    const rows = dataRows();
    expect(rows.length).toBeGreaterThan(5);
    expect(rows.length).toBeLessThan(40); // 600 px of 44 px rows, plus overscan
    expect(rows[0]).toHaveAttribute("aria-rowindex", "2");
    expect(within(rows[0]).getByRole("link", { name: "drn-0001" })).toHaveAttribute("href", "/drones/drn-0001");
  });

  test("shows each column, with the battery as a meter and a dash for what is unknown", () => {
    const drones: DroneState[] = [
      { kind: "drone", drone_id: "drn-0001", status: "ONLINE", battery_pct: 82.4, motor_temp_c: 41.53, open_alerts: 2, last_seen_at: new Date(Date.now() - 12_000).toISOString(), version: "v" },
      { kind: "drone", drone_id: "drn-0002", status: "OFFLINE", battery_pct: 12, motor_temp_c: 20, open_alerts: 0, version: "v" },
      { kind: "drone", drone_id: "drn-0003", status: "UNKNOWN", open_alerts: 0, version: "v" },
    ];
    render(<DroneTable drones={drones} />);
    const [first, second, third] = dataRows();
    expect(first).toHaveTextContent("drn-0001Online82%41.5 °C212 s ago");
    expect(within(first).getByRole("meter", { name: "Battery" })).toHaveAttribute("aria-valuenow", "82");
    expect(within(second).getByRole("meter").firstElementChild).toHaveClass("bg-status-critical"); // low battery
    expect(second).toHaveTextContent("Offline");
    expect(second).toHaveTextContent("never");
    expect(third).toHaveTextContent("drn-0003Unknown——0never");
  });

  test("colours the open alert count by the drone's worst severity", () => {
    const drones: DroneState[] = [
      { kind: "drone", drone_id: "drn-0001", status: "ONLINE", open_alerts: 2, worst_severity: "CRITICAL", version: "v" },
      { kind: "drone", drone_id: "drn-0002", status: "ONLINE", open_alerts: 1, worst_severity: "WARN", version: "v" },
      { kind: "drone", drone_id: "drn-0003", status: "ONLINE", open_alerts: 0, version: "v" },
    ];
    render(<DroneTable drones={drones} />);
    const count = (row: HTMLElement) => within(row).getAllByRole("cell")[4];
    const [first, second, third] = dataRows();
    expect(count(first)).toHaveClass("text-status-critical", "font-semibold");
    expect(count(second)).toHaveClass("text-status-warning", "font-semibold");
    expect(count(third)).not.toHaveClass("font-semibold");
    expect(count(third).className).not.toMatch(/text-status/);
    // Not by colour alone: screen readers hear the severity.
    expect(count(first)).toHaveTextContent("2, critical");
    expect(count(second)).toHaveTextContent("1, warning");
    expect(count(third)).toHaveTextContent(/^0$/);
  });

  test("a row opens the drone's Inspector; its link does too, without the row's handler", async () => {
    const user = userEvent.setup();
    render(<DroneTable drones={fleet(3)} />);
    await user.click(within(dataRows()[1]).getByText("Online"));
    expect(router.push).toHaveBeenCalledExactlyOnceWith("/drones/drn-0002");
    await user.click(screen.getByRole("link", { name: "drn-0003" }));
    expect(router.push).toHaveBeenCalledOnce();
  });

  test("says when no drone matches", () => {
    render(<DroneTable drones={[]} />);
    expect(screen.getByText("No drones match.")).toBeInTheDocument();
  });

  test("last seen moves on every second", () => {
    vi.useFakeTimers();
    try {
      const drones = fleet(1);
      drones[0].last_seen_at = new Date(Date.now() - 10_000).toISOString();
      const { unmount } = render(<DroneTable drones={drones} />);
      expect(dataRows()[0]).toHaveTextContent("10 s ago");
      act(() => vi.advanceTimersByTime(3000));
      expect(dataRows()[0]).toHaveTextContent("13 s ago");
      unmount();
    } finally {
      vi.useRealTimers();
    }
  });

  test("has no accessibility violations", async () => {
    const { container } = render(<DroneTable drones={fleet(5)} />);
    expect(await axe(container)).toHaveNoViolations();
  });
});
