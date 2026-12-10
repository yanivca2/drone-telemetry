import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { TooltipProvider } from "@/components/ui/tooltip";
import type { Alert, DroneState } from "@/lib/api";
import { noFilters } from "@/lib/fleetFilters";
import { alert } from "@/test/fixtures";
import { testRules } from "@/test/msw/handlers";
import { router } from "@/test/navigation";

import { DroneTable, type DroneTableProps, filterBadges } from "./DroneTable";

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

const table = (over: Partial<DroneTableProps> & { drones: DroneState[] }) =>
  render(
    <TooltipProvider>
      <DroneTable total={1010} alertsByDrone={new Map()} rules={testRules} filters={noFilters} onFilter={() => {}} idText="" onIdText={() => {}} {...over} />
    </TooltipProvider>,
  );

const dataRows = () => screen.getAllByRole("row").slice(1); // after the header
const ids = () => dataRows().map((r) => within(r).getByRole("link").textContent);
const header = (name: RegExp | string) => screen.getByRole("columnheader", { name });

beforeEach(() => vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-09T10:00:30Z") }));
afterEach(() => vi.useRealTimers());

describe("DroneTable", () => {
  test("shows a page of 12 by default, the count of the fleet, and pages through the rest", async () => {
    const user = userEvent.setup();
    const { rerender } = table({ drones: fleet(30), total: 1010 });
    expect(dataRows()).toHaveLength(12);
    expect(screen.getByText("1–12 of 30")).toBeInTheDocument();
    rerender(
      <TooltipProvider>
        <DroneTable drones={fleet(120)} total={1010} alertsByDrone={new Map()} rules={testRules} filters={noFilters} onFilter={() => {}} idText="" onIdText={() => {}} pageSize={50} />
      </TooltipProvider>,
    );
    const grid = screen.getByRole("table", { name: "Drones" });
    expect(grid).toHaveAttribute("aria-rowcount", "121");
    expect(screen.getByText("120 of 1,010")).toBeInTheDocument();
    expect(dataRows()).toHaveLength(50);
    expect(dataRows()[0]).toHaveAttribute("aria-rowindex", "2");
    expect(within(dataRows()[0]).getByRole("link", { name: "drn-0001" })).toHaveAttribute("href", "/drones/drn-0001");
    expect(screen.getByText("1–50 of 120")).toBeInTheDocument();
    const previous = screen.getByRole("button", { name: "Previous" });
    const next = screen.getByRole("button", { name: "Next" });
    expect(previous).toBeDisabled();

    await user.click(next);
    expect(screen.getByText("51–100 of 120")).toBeInTheDocument();
    expect(ids()[0]).toBe("drn-0051");
    expect(dataRows()[0]).toHaveAttribute("aria-rowindex", "52");
    await user.click(next);
    expect(screen.getByText("101–120 of 120")).toBeInTheDocument();
    expect(dataRows()).toHaveLength(20);
    expect(next).toBeDisabled();
    await user.click(previous);
    expect(screen.getByText("51–100 of 120")).toBeInTheDocument();
  });

  test("a smaller page size, and a new filter starts from the first page", async () => {
    const user = userEvent.setup();
    const { rerender } = table({ drones: fleet(7), pageSize: 3 });
    await user.click(screen.getByRole("button", { name: "Next" }));
    expect(ids()).toEqual(["drn-0004", "drn-0005", "drn-0006"]);
    rerender(
      <TooltipProvider>
        <DroneTable drones={fleet(7)} total={7} alertsByDrone={new Map()} rules={testRules} filters={{ ...noFilters, hasAlert: true }} onFilter={() => {}} idText="" onIdText={() => {}} pageSize={3} />
      </TooltipProvider>,
    );
    expect(ids()).toEqual(["drn-0001", "drn-0002", "drn-0003"]);
    expect(screen.getByText("1–3 of 7")).toBeInTheDocument();
  });

  test("shows each column: status with its age, the battery bar, the motor temperature against the rule, and the alert type", () => {
    const drones: DroneState[] = [
      { kind: "drone", drone_id: "drn-0001", status: "ONLINE", battery_pct: 82.4, motor_temp_c: 93.33, open_alerts: 2, worst_severity: "CRITICAL", last_seen_at: "2026-12-09T10:00:29Z", version: "v" },
      { kind: "drone", drone_id: "drn-0002", status: "OFFLINE", battery_pct: 22, motor_temp_c: 20, open_alerts: 1, worst_severity: "WARN", last_seen_at: "2026-12-09T09:46:00Z", version: "v" },
      { kind: "drone", drone_id: "drn-0003", status: "UNKNOWN", open_alerts: 0, version: "v" },
      { kind: "drone", drone_id: "drn-0004", status: "ONLINE", battery_pct: 14, motor_temp_c: 74.2, open_alerts: 1, worst_severity: "WARN", last_seen_at: "2026-12-09T10:00:28Z", version: "v" },
    ];
    const alerts = new Map<string, Alert[]>([
      ["drn-0001", [alert("a1"), alert("a2", { rule: "low_battery", severity: "WARN" })]],
      ["drn-0002", [alert("a3", { rule: "weak_signal", severity: "WARN", drone_id: "drn-0002" })]],
      // drn-0004's alert is not in the feed yet: the severity stands in.
    ]);
    table({ drones, alertsByDrone: alerts });
    const [first, second, fourth, third] = dataRows(); // worst alerts first, then by ID
    expect(first).toHaveTextContent("drn-0001Online· 1 s82▲ critical, 93.3Overheat+1, critical");
    expect(within(first).getByRole("progressbar", { name: "Battery" })).toHaveAttribute("aria-valuenow", "82.4");
    expect(within(first).getByText("Overheat", { exact: false })).toHaveAttribute("data-severity", "CRITICAL");
    expect(within(first).getByRole("cell", { name: /93\.3/ })).toHaveClass("text-right");
    // Offline: the age amber, the last battery reading without a bar, no temperature.
    expect(second).toHaveTextContent("drn-0002Offline· 14 min22 (last)—Weak signal, warning");
    expect(within(second).getByText("· 14 min")).toHaveClass("text-status-warning");
    expect(within(second).queryByRole("progressbar")).not.toBeInTheDocument();
    expect(third).toHaveTextContent("drn-0003Unknown· never———");
    expect(fourth).toHaveTextContent("drn-0004Online· 2 s1474.2Warning");
    expect(within(fourth).getByText("14")).toHaveClass("text-status-critical");
    // The footer explains the symbol, from the rule.
    expect(screen.getByText("▲ = above hard limit (85 °C)")).toBeInTheDocument();
  });

  test("the alert column waits for the feed before counting the other alerts", () => {
    const drones: DroneState[] = [{ kind: "drone", drone_id: "drn-0001", status: "ONLINE", open_alerts: 2, worst_severity: "CRITICAL", version: "v" }];
    const { rerender } = table({ drones, alertsByDrone: undefined });
    expect(dataRows()[0]).toHaveTextContent(/Critical$/);
    rerender(
      <TooltipProvider>
        <DroneTable drones={drones} total={1} alertsByDrone={new Map()} rules={undefined} filters={noFilters} onFilter={() => {}} idText="" onIdText={() => {}} />
      </TooltipProvider>,
    );
    expect(dataRows()[0]).toHaveTextContent(/Critical\+1$/); // the feed has no alert of its own for it
    expect(screen.queryByText(/hard limit/)).not.toBeInTheDocument(); // no rules: no legend
  });

  test("sortable headers: the worst alerts first by default, then by the column clicked, each way", async () => {
    const user = userEvent.setup();
    const drones: DroneState[] = [
      { kind: "drone", drone_id: "drn-0001", status: "ONLINE", battery_pct: 50, motor_temp_c: 30, open_alerts: 0, version: "v" },
      { kind: "drone", drone_id: "drn-0002", status: "OFFLINE", battery_pct: 10, motor_temp_c: 90, open_alerts: 1, worst_severity: "WARN", version: "v" },
      { kind: "drone", drone_id: "drn-0003", status: "ONLINE", battery_pct: 70, motor_temp_c: 60, open_alerts: 1, worst_severity: "CRITICAL", version: "v" },
    ];
    table({ drones });
    expect(header(/Alert/)).toHaveAttribute("aria-sort", "descending");
    expect(ids()).toEqual(["drn-0003", "drn-0002", "drn-0001"]);

    await user.click(within(header(/Motor °C/)).getByRole("button"));
    expect(header(/Motor °C/)).toHaveAttribute("aria-sort", "descending");
    expect(header(/Alert/)).toHaveAttribute("aria-sort", "none");
    expect(ids()).toEqual(["drn-0002", "drn-0003", "drn-0001"]);
    await user.click(within(header(/Motor °C/)).getByRole("button"));
    expect(header(/Motor °C/)).toHaveAttribute("aria-sort", "ascending");
    expect(ids()).toEqual(["drn-0001", "drn-0003", "drn-0002"]);

    await user.click(within(header(/^Drone/)).getByRole("button")); // IDs start ascending
    expect(header(/^Drone/)).toHaveAttribute("aria-sort", "ascending");
    expect(ids()).toEqual(["drn-0001", "drn-0002", "drn-0003"]);
    await user.click(within(header(/Battery/)).getByRole("button"));
    expect(ids()).toEqual(["drn-0003", "drn-0001", "drn-0002"]);
    await user.click(within(header(/Status/)).getByRole("button")); // descending: Unknown, Offline, Online
    expect(ids()).toEqual(["drn-0002", "drn-0001", "drn-0003"]);
    await user.click(within(header(/Status/)).getByRole("button")); // ascending: Online first
    expect(ids()).toEqual(["drn-0001", "drn-0003", "drn-0002"]);
  });

  test("the Columns menu hides and shows columns", async () => {
    const user = userEvent.setup();
    table({ drones: fleet(2) });
    expect(screen.getAllByRole("columnheader")).toHaveLength(6);
    await user.click(screen.getByRole("button", { name: "Columns" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "Battery %" }));
    expect(screen.queryByRole("columnheader", { name: /Battery/ })).not.toBeInTheDocument();
    expect(screen.getAllByRole("columnheader")).toHaveLength(5);
    expect(within(dataRows()[0]).queryByRole("progressbar")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Columns" }));
    await user.click(await screen.findByRole("menuitemcheckbox", { name: "Battery %" }));
    expect(screen.getAllByRole("columnheader")).toHaveLength(6);
  });

  test("the toolbar shows the active filters as badges that clear them, and the ID filter box", async () => {
    const user = userEvent.setup();
    const onFilter = vi.fn();
    const onIdText = vi.fn();
    table({ drones: fleet(1), filters: { status: new Set(["ONLINE", "UNKNOWN"]), q: "drn", hasAlert: true, lowBattery: true }, onFilter, idText: "drn", onIdText });
    expect(filterBadges({ ...noFilters, status: new Set(["OFFLINE"]) })).toEqual([{ key: "status", label: "Offline" }]);
    expect(screen.getByText("Online, Unknown")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Clear filter: Has open alert" }));
    expect(onFilter).toHaveBeenLastCalledWith({ hasAlert: false });
    await user.click(screen.getByRole("button", { name: "Clear filter: Low battery" }));
    expect(onFilter).toHaveBeenLastCalledWith({ lowBattery: false });
    await user.click(screen.getByRole("button", { name: "Clear filter: Online, Unknown" }));
    expect(onFilter).toHaveBeenLastCalledWith({ status: new Set() });
    const box = screen.getByRole("searchbox", { name: "Filter by drone ID" });
    expect(box).toHaveValue("drn");
    await user.type(box, "-");
    expect(onIdText).toHaveBeenLastCalledWith("drn-");
  });

  test("a row opens the drone's page and stays marked; its link does too, without the row's handler", async () => {
    const user = userEvent.setup();
    table({ drones: fleet(3) });
    await user.click(within(dataRows()[1]).getByText("Online"));
    expect(router.push).toHaveBeenCalledExactlyOnceWith("/drones/drn-0002");
    expect(dataRows()[1]).toHaveAttribute("data-state", "selected");
    expect(dataRows()[0]).not.toHaveAttribute("data-state");
    await user.click(screen.getByRole("link", { name: "drn-0003" }));
    expect(router.push).toHaveBeenCalledOnce();
  });

  test("says when no drone matches, and counts what is shown when the fleet's size is not known", () => {
    const { rerender } = table({ drones: [] });
    expect(screen.getByText("No drones match.")).toBeInTheDocument();
    expect(screen.getByText("0 of 0")).toBeInTheDocument();
    rerender(
      <TooltipProvider>
        <DroneTable drones={fleet(2)} total={undefined} alertsByDrone={new Map()} rules={testRules} filters={noFilters} onFilter={() => {}} idText="" onIdText={() => {}} />
      </TooltipProvider>,
    );
    expect(screen.getByText("2 shown")).toBeInTheDocument();
  });

  test("has no accessibility violations", async () => {
    const { container } = table({ drones: fleet(5) });
    expect(await axe(container)).toHaveNoViolations();
  });
});
