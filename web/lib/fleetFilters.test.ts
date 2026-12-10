import { describe, expect, test } from "vitest";

import type { DroneState } from "./api";
import { type Sort, defaultSort, hasFilter, isLowBattery, noFilters, parseFilters, severityRank, sortDrones, visibleDrones, writeFilters } from "./fleetFilters";
import { ago, agoShort, clockUTC } from "./time";

const d = (id: string, status: DroneState["status"], open_alerts = 0): DroneState => ({
  kind: "drone", drone_id: id, status, open_alerts, version: "2026-12-09T10:00:00Z",
});

describe("fleet filters", () => {
  test("read from the URL, ignoring what they do not know", () => {
    const f = parseFilters(new URLSearchParams("status=online,OFFLINE,flying&q=drn-00&has_alert=true&low_battery=true&other=1"));
    expect([...f.status]).toEqual(["ONLINE", "OFFLINE"]);
    expect(f).toMatchObject({ q: "drn-00", hasAlert: true, lowBattery: true });
    expect(parseFilters(new URLSearchParams(""))).toEqual({ status: new Set(), q: "", hasAlert: false, lowBattery: false });
    expect(parseFilters(new URLSearchParams(""))).toEqual(noFilters);
    expect(hasFilter(noFilters)).toBe(false);
    expect(hasFilter({ ...noFilters, q: "drn" })).toBe(false); // the ID text is a search, not a filter
    expect(hasFilter(f)).toBe(true);
    expect(hasFilter({ ...noFilters, lowBattery: true })).toBe(true);
  });

  test("written back in a fixed order, keeping other params and leaving empty ones out", () => {
    const params = writeFilters(new URLSearchParams("other=1&q=old"), { status: new Set(["UNKNOWN", "ONLINE"]), q: "drn", hasAlert: true, lowBattery: true });
    expect(params.toString()).toBe("other=1&q=drn&status=online%2Cunknown&has_alert=true&low_battery=true");
    expect(writeFilters(params, noFilters).toString()).toBe("other=1");
  });

  test("sort by worst severity, then most open alerts, then ID, as the server does", () => {
    const s = (id: string, open: number, worst?: "WARN" | "CRITICAL") => ({ ...d(id, "ONLINE", open), worst_severity: worst });
    const fleet = [s("drn-0001", 0), s("drn-0002", 3, "WARN"), s("drn-0003", 1, "CRITICAL"), s("drn-0004", 1, "WARN"), s("drn-0005", 2, "CRITICAL")];
    expect(visibleDrones(fleet, noFilters).map((x) => x.drone_id)).toEqual([
      "drn-0005", "drn-0003", "drn-0002", "drn-0004", "drn-0001",
    ]);
    expect([severityRank("CRITICAL"), severityRank("WARN"), severityRank(undefined)]).toEqual([2, 1, 0]);
  });

  test("keep the matching drones, most alerts first, then by ID", () => {
    const fleet = [d("drn-0003", "ONLINE"), d("drn-0001", "OFFLINE", 1), d("drn-0002", "ONLINE", 2), d("DRN-0100", "UNKNOWN"), d("drn-0001", "ONLINE")];
    const ids = (f: Partial<Parameters<typeof visibleDrones>[1]>) =>
      visibleDrones(fleet, { ...noFilters, ...f }).map((x) => `${x.drone_id}/${x.status}`);
    expect(ids({})).toEqual(["drn-0002/ONLINE", "drn-0001/OFFLINE", "DRN-0100/UNKNOWN", "drn-0001/ONLINE", "drn-0003/ONLINE"]);
    expect(ids({ status: new Set(["ONLINE"]) })).toEqual(["drn-0002/ONLINE", "drn-0001/ONLINE", "drn-0003/ONLINE"]);
    expect(ids({ q: "drn-01" })).toEqual(["DRN-0100/UNKNOWN"]);
    expect(ids({ hasAlert: true })).toEqual(["drn-0002/ONLINE", "drn-0001/OFFLINE"]);
  });

  test("keep the drones low on battery, below the server's line or the default 20 %", () => {
    const b = (id: string, battery_pct?: number) => ({ ...d(id, "ONLINE"), battery_pct });
    const fleet = [b("drn-0001", 19.9), b("drn-0002", 20), b("drn-0003"), b("drn-0004", 24)];
    const low = { ...noFilters, lowBattery: true };
    expect(visibleDrones(fleet, low).map((x) => x.drone_id)).toEqual(["drn-0001"]);
    expect(visibleDrones(fleet, low, 25).map((x) => x.drone_id)).toEqual(["drn-0001", "drn-0002", "drn-0004"]);
    expect([isLowBattery(fleet[0]), isLowBattery(fleet[1]), isLowBattery(fleet[2])]).toEqual([true, false, false]);
  });

  test("sort by any column, ties by ID, missing readings last", () => {
    const s = (id: string, over: Partial<DroneState>) => ({ ...d(id, "ONLINE"), ...over });
    const fleet = [
      s("drn-0003", { battery_pct: 50, motor_temp_c: 90, open_alerts: 1, worst_severity: "CRITICAL", last_seen_at: "2026-12-09T10:00:00Z" }),
      s("drn-0001", { battery_pct: 50, motor_temp_c: 30, status: "OFFLINE", last_seen_at: "2026-12-09T09:00:00Z" }),
      s("drn-0002", { battery_pct: 10, status: "UNKNOWN" }),
      s("drn-0004", { battery_pct: 70, motor_temp_c: 60, open_alerts: 1, worst_severity: "WARN", last_seen_at: "2026-12-09T10:00:05Z" }),
    ];
    const ids = (sort: Sort) => sortDrones(fleet, sort).map((x) => x.drone_id);
    expect(defaultSort).toEqual({ key: "alert", dir: "desc" });
    expect(ids(defaultSort)).toEqual(["drn-0003", "drn-0004", "drn-0001", "drn-0002"]); // the list's own order
    expect(ids({ key: "alert", dir: "asc" })).toEqual(["drn-0002", "drn-0001", "drn-0004", "drn-0003"]);
    expect(ids({ key: "drone", dir: "asc" })).toEqual(["drn-0001", "drn-0002", "drn-0003", "drn-0004"]);
    expect(ids({ key: "drone", dir: "desc" })).toEqual(["drn-0004", "drn-0003", "drn-0002", "drn-0001"]);
    expect(ids({ key: "status", dir: "asc" })).toEqual(["drn-0004", "drn-0003", "drn-0001", "drn-0002"]); // Online (newest seen first), Offline, Unknown
    expect(ids({ key: "status", dir: "desc" })).toEqual(["drn-0002", "drn-0001", "drn-0004", "drn-0003"]);
    expect(ids({ key: "battery", dir: "asc" })).toEqual(["drn-0002", "drn-0001", "drn-0003", "drn-0004"]);
    expect(ids({ key: "battery", dir: "desc" })).toEqual(["drn-0004", "drn-0001", "drn-0003", "drn-0002"]);
    expect(ids({ key: "temp", dir: "desc" })).toEqual(["drn-0003", "drn-0004", "drn-0001", "drn-0002"]); // no reading last
    expect(ids({ key: "temp", dir: "asc" })).toEqual(["drn-0001", "drn-0004", "drn-0003", "drn-0002"]);
  });
});

describe("ago", () => {
  const now = Date.parse("2026-12-09T12:00:00Z");
  test.each([
    [undefined, "never"],
    ["2026-12-09T12:00:00Z", "just now"],
    ["2026-12-09T12:00:01Z", "just now"], // a little ahead of this clock
    ["2026-12-09T11:59:48Z", "12 s ago"],
    ["2026-12-09T11:56:00Z", "4 min ago"],
    ["2026-12-09T09:00:00Z", "3 h ago"],
    ["2026-12-07T12:00:00Z", "2 d ago"],
  ])("%s is %s", (time, want) => {
    expect(ago(time, now)).toBe(want);
  });
});

describe("agoShort", () => {
  const now = Date.parse("2026-12-09T12:00:00Z");
  test.each([
    [undefined, "never"],
    ["2026-12-09T12:00:00Z", "now"],
    ["2026-12-09T12:00:01Z", "now"], // a little ahead of this clock
    ["2026-12-09T11:59:48Z", "12 s"],
    ["2026-12-09T11:56:00Z", "4 min"],
    ["2026-12-09T09:00:00Z", "3 h"],
    ["2026-12-07T12:00:00Z", "2 d"],
  ])("%s is %s", (time, want) => {
    expect(agoShort(time, now)).toBe(want);
  });
});

test("clockUTC shows a time as HH:MM:SS in UTC", () => {
  expect(clockUTC("2026-12-09T21:20:52.123Z")).toBe("21:20:52");
});
