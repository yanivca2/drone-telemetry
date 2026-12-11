import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import type { DroneState } from "@/lib/api";
import { noFilters } from "@/lib/fleetFilters";
import { alert } from "@/test/fixtures";
import { testDrones, testRules, testSummary } from "@/test/msw/handlers";

import { SummaryTiles } from "./SummaryTiles";

const card = (name: RegExp | string) => screen.getByRole("button", { name });
const drones: DroneState[] = [...testDrones, { kind: "drone", drone_id: "drn-0004", status: "ONLINE", battery_pct: 19.9, open_alerts: 0, version: "v" }];

beforeEach(() => vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-09T10:10:00Z") }));
afterEach(() => vi.useRealTimers());

describe("SummaryTiles", () => {
  test("four KPI cards: online of total with a bar, offline, open alerts with their breakdown, and low battery", () => {
    const alerts = [
      alert("a1"), // critical, opened 10 min ago, still Active: unacknowledged too long
      alert("a2", { severity: "WARN", rule: "low_battery", drone_id: "drn-0002", opened_at: "2026-12-09T10:09:00Z" }),
      alert("a3", { status: "ACKNOWLEDGED" }), // acknowledged: not waiting
      alert("a4", { status: "RESOLVED" }), // fading out: not open
    ];
    render(<SummaryTiles summary={{ ...testSummary, total: 1234, online: 1200, open_alerts: 3 }} drones={drones} alerts={alerts} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(screen.getByRole("region", { name: "Fleet summary" })).toBeInTheDocument();
    expect(card(/^Online/)).toHaveTextContent("Online1,200/ 1,234");
    expect(screen.getByRole("progressbar", { name: "Share of the fleet online" })).toHaveAttribute("aria-valuenow", "97");
    expect(screen.getByText("1,200")).toHaveClass("text-status-nominal");
    expect(card(/^Offline/)).toHaveTextContent("Offline1");
    expect(card(/^Open alerts/)).toHaveTextContent("Open alerts32 critical · 1 warning1 unacknowledged > 5 min");
    expect(screen.getByText("3")).toHaveClass("text-status-critical");
    expect(card(/^Low battery/)).toHaveTextContent("Low battery (< 20 %)2"); // drn-0002 at 12 and drn-0004 at 19.9
    expect(screen.getByText("2")).toHaveClass("text-status-warning");
  });

  test("the open-alert count is the feed's once it has loaded, so it matches the breakdown; the summary's stands in before that", () => {
    const alerts = [alert("a1"), alert("a2", { severity: "WARN", rule: "low_battery", drone_id: "drn-0002" })];
    const { rerender } = render(<SummaryTiles summary={{ ...testSummary, open_alerts: 7 }} drones={drones} alerts={undefined} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(card(/^Open alerts/)).toHaveTextContent(/^Open alerts7$/); // the feed has not loaded: the summary's count, no breakdown
    rerender(<SummaryTiles summary={{ ...testSummary, open_alerts: 7 }} drones={drones} alerts={alerts} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(card(/^Open alerts/)).toHaveTextContent(/^Open alerts21 critical · 1 warning/);
    // The feed can load before the counts: its number shows at once, not a skeleton.
    rerender(<SummaryTiles summary={undefined} drones={drones} alerts={alerts} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(card(/^Open alerts/)).toHaveTextContent(/^Open alerts21 critical · 1 warning/);
    expect(within(card(/^Open alerts/)).queryByText("Loading")).not.toBeInTheDocument();
  });

  test("zero counts are not coloured, and nothing is said about alerts that are not there", () => {
    render(<SummaryTiles summary={testSummary} drones={[testDrones[0]]} alerts={[]} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(within(card(/^Online/)).getByText("1")).toHaveClass("text-status-nominal");
    expect(card(/^Open alerts/)).toHaveTextContent(/^Open alerts0$/);
    expect(within(card(/^Open alerts/)).getByText("0")).not.toHaveClass("text-status-critical");
    expect(card(/^Low battery/)).toHaveTextContent(/^Low battery \(< 20 %\)0$/);
    expect(within(card(/^Low battery/)).getByText("0")).not.toHaveClass("text-status-warning");
  });

  test("the low-battery line is the server's rule when it has one, else 20 %", () => {
    const rules = [{ ...testRules[0], breach: { op: "<" as const, value: 25 } }];
    const { rerender } = render(<SummaryTiles summary={testSummary} drones={[{ ...testDrones[0], battery_pct: 22 }]} alerts={[]} rules={rules} filters={noFilters} onFilter={() => {}} />);
    expect(card(/^Low battery/)).toHaveTextContent("Low battery (< 25 %)1");
    rerender(<SummaryTiles summary={testSummary} drones={[{ ...testDrones[0], battery_pct: 22 }]} alerts={[]} rules={undefined} filters={noFilters} onFilter={() => {}} />);
    expect(card(/^Low battery/)).toHaveTextContent("Low battery (< 20 %)0");
  });

  test("each card is a filter: pressed when its filter is on, and toggling it; the status cards replace each other", async () => {
    const user = userEvent.setup();
    const onFilter = vi.fn();
    const { rerender } = render(<SummaryTiles summary={testSummary} drones={drones} alerts={[]} rules={testRules} filters={noFilters} onFilter={onFilter} />);
    for (const name of [/^Online/, /^Offline/, /^Open alerts/, /^Low battery/]) expect(card(name)).toHaveAttribute("aria-pressed", "false");

    await user.click(card(/^Online/));
    expect(onFilter).toHaveBeenLastCalledWith({ status: new Set(["ONLINE"]) });
    await user.click(card(/^Open alerts/));
    expect(onFilter).toHaveBeenLastCalledWith({ hasAlert: true });
    await user.click(card(/^Low battery/));
    expect(onFilter).toHaveBeenLastCalledWith({ lowBattery: true });

    rerender(<SummaryTiles summary={testSummary} drones={drones} alerts={[]} rules={testRules} filters={{ ...noFilters, status: new Set(["ONLINE"]), hasAlert: true }} onFilter={onFilter} />);
    expect(card(/^Online/)).toHaveAttribute("aria-pressed", "true");
    expect(card(/^Open alerts/)).toHaveAttribute("aria-pressed", "true");
    expect(screen.getAllByText("Filtering")).toHaveLength(2);
    await user.click(card(/^Online/)); // pressed again: off
    expect(onFilter).toHaveBeenLastCalledWith({ status: new Set() });
    await user.click(card(/^Offline/)); // the other status: replaces Online
    expect(onFilter).toHaveBeenLastCalledWith({ status: new Set(["OFFLINE"]) });
    await user.click(card(/^Open alerts/));
    expect(onFilter).toHaveBeenLastCalledWith({ hasAlert: false });

    // Two statuses at once (from a link) press neither status card.
    rerender(<SummaryTiles summary={testSummary} drones={drones} alerts={[]} rules={testRules} filters={{ ...noFilters, status: new Set(["ONLINE", "OFFLINE"]) }} onFilter={onFilter} />);
    expect(card(/^Online/)).toHaveAttribute("aria-pressed", "false");
    expect(card(/^Offline/)).toHaveAttribute("aria-pressed", "false");
  });

  test("the cards pulse until the counts load, and the low-battery card until the drones do", () => {
    const { container } = render(<SummaryTiles summary={undefined} drones={undefined} alerts={undefined} rules={undefined} filters={noFilters} onFilter={() => {}} />);
    expect(container.querySelectorAll('[data-slot="skeleton"]')).toHaveLength(4);
    expect(screen.getAllByText("Loading")).toHaveLength(4); // for screen readers
    expect(screen.queryByText(/critical/)).not.toBeInTheDocument();
  });

  test("dashes, not skeletons, when the counts could not be loaded", () => {
    const { container } = render(<SummaryTiles summary={undefined} failed drones={undefined} alerts={undefined} rules={undefined} filters={noFilters} onFilter={() => {}} />);
    expect(screen.getAllByText("—")).toHaveLength(4);
    expect(container.querySelector('[data-slot="skeleton"]')).toBeNull();
  });
});
