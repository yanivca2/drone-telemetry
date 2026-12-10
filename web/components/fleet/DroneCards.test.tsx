import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import type { Alert, DroneState } from "@/lib/api";
import { noFilters } from "@/lib/fleetFilters";
import { alert } from "@/test/fixtures";
import { testRules } from "@/test/msw/handlers";

import { DroneCards, cardSorts } from "./DroneCards";

const drones: DroneState[] = [
  { kind: "drone", drone_id: "drn-0001", status: "ONLINE", battery_pct: 82.4, motor_temp_c: 93.33, open_alerts: 2, worst_severity: "CRITICAL", last_seen_at: "2026-12-09T10:00:29Z", version: "v" },
  { kind: "drone", drone_id: "drn-0002", status: "OFFLINE", battery_pct: 22, motor_temp_c: 20, open_alerts: 1, worst_severity: "WARN", last_seen_at: "2026-12-09T09:46:00Z", version: "v" },
  { kind: "drone", drone_id: "drn-0003", status: "ONLINE", battery_pct: 14, motor_temp_c: 40, open_alerts: 0, last_seen_at: "2026-12-09T10:00:28Z", version: "v" },
];
const alerts = new Map<string, Alert[]>([["drn-0001", [alert("a1"), alert("a2", { rule: "low_battery", severity: "WARN" })]]]);

const cards = () => within(screen.getByRole("list", { name: "Drones" })).getAllByRole("link");
const ids = () => cards().map((c) => c.getAttribute("href")!.replace("/drones/", ""));

beforeEach(() => vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-09T10:00:30Z") }));
afterEach(() => vi.useRealTimers());

describe("DroneCards", () => {
  test("one tappable card per drone: ID and alert type, then presence, battery and temperature", async () => {
    const { container } = render(<DroneCards drones={drones} total={1010} alertsByDrone={alerts} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(screen.getByText("3 of 1,010")).toBeInTheDocument();
    const [first, second, third] = cards();
    expect(first).toHaveTextContent("drn-0001Overheat+1, criticalOnline · 1 s82%▲ critical, 93.3 °C");
    expect(screen.getByRole("button", { name: /^Sort: Alerts.*descending; change the order$/ })).toBeInTheDocument();
    expect(within(first).getByRole("progressbar", { name: "Battery" })).toBeInTheDocument();
    // Offline: the age amber, the last battery reading as text, no temperature. Its alert is not in the feed yet: the severity stands in.
    expect(second).toHaveTextContent("drn-0002WarningOffline · 14 min22% (last)—");
    expect(within(second).getByText("14 min")).toHaveClass("text-status-warning");
    expect(third).toHaveTextContent("drn-0003Online · 2 s14%40.0 °C");
    expect(within(third).queryByText(/critical|warning/i)).not.toBeInTheDocument();
    expect(await axe(container)).toHaveNoViolations();
  });

  test("the Sort button cycles through the orders", async () => {
    const user = userEvent.setup();
    render(<DroneCards drones={drones} total={3} alertsByDrone={alerts} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(cardSorts.map((c) => c.label)).toEqual(["Alerts", "Temp", "Battery", "ID"]);
    const sort = () => screen.getByRole("button", { name: /^Sort: / });
    expect(sort()).toHaveTextContent("Sort: Alerts");
    expect(ids()).toEqual(["drn-0001", "drn-0002", "drn-0003"]);
    await user.click(sort());
    expect(sort()).toHaveTextContent("Sort: Temp");
    expect(ids()).toEqual(["drn-0001", "drn-0003", "drn-0002"]);
    await user.click(sort());
    expect(sort()).toHaveTextContent("Sort: Battery");
    expect(ids()).toEqual(["drn-0003", "drn-0002", "drn-0001"]);
    await user.click(sort());
    expect(sort()).toHaveTextContent("Sort: ID");
    await user.click(sort());
    expect(sort()).toHaveTextContent("Sort: Alerts"); // round again
  });

  test("Load more shows the next page of cards; a filter chip clears its filter", async () => {
    const user = userEvent.setup();
    const onFilter = vi.fn();
    const many = Array.from({ length: 7 }, (_, i) => ({ ...drones[2], drone_id: `drn-01${i}` }));
    render(<DroneCards drones={many} total={undefined} alertsByDrone={undefined} rules={undefined} filters={{ ...noFilters, hasAlert: true }} onFilter={onFilter} pageSize={3} />);
    expect(screen.getByText("7 shown")).toBeInTheDocument();
    expect(cards()).toHaveLength(3);
    await user.click(screen.getByRole("button", { name: "Load more" }));
    expect(cards()).toHaveLength(6);
    await user.click(screen.getByRole("button", { name: "Load more" }));
    expect(cards()).toHaveLength(7);
    expect(screen.queryByRole("button", { name: "Load more" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Clear filter: Has open alert" }));
    expect(onFilter).toHaveBeenCalledWith({ hasAlert: false });
  });

  test("says when no drone matches", () => {
    render(<DroneCards drones={[]} total={3} alertsByDrone={new Map()} rules={testRules} filters={noFilters} onFilter={() => {}} />);
    expect(screen.getByText("No drones match.")).toBeInTheDocument();
  });
});
