import { describe, expect, test } from "vitest";

import type { DroneState } from "./api";
import { parseFilters, severityRank, visibleDrones, writeFilters } from "./fleetFilters";
import { ago, agoShort, clockUTC } from "./time";

const d = (id: string, status: DroneState["status"], open_alerts = 0): DroneState => ({
  kind: "drone", drone_id: id, status, open_alerts, version: "2026-12-09T10:00:00Z",
});

describe("fleet filters", () => {
  test("read from the URL, ignoring what they do not know", () => {
    const f = parseFilters(new URLSearchParams("status=online,OFFLINE,flying&q=drn-00&has_alert=true&other=1"));
    expect([...f.status]).toEqual(["ONLINE", "OFFLINE"]);
    expect(f).toMatchObject({ q: "drn-00", hasAlert: true });
    expect(parseFilters(new URLSearchParams(""))).toEqual({ status: new Set(), q: "", hasAlert: false });
  });

  test("written back in a fixed order, keeping other params and leaving empty ones out", () => {
    const params = writeFilters(new URLSearchParams("other=1&q=old"), { status: new Set(["UNKNOWN", "ONLINE"]), q: "drn", hasAlert: true });
    expect(params.toString()).toBe("other=1&q=drn&status=online%2Cunknown&has_alert=true");
    expect(writeFilters(params, { status: new Set(), q: "", hasAlert: false }).toString()).toBe("other=1");
  });

  test("sort by worst severity, then most open alerts, then ID, as the server does", () => {
    const s = (id: string, open: number, worst?: "WARN" | "CRITICAL") => ({ ...d(id, "ONLINE", open), worst_severity: worst });
    const fleet = [s("drn-0001", 0), s("drn-0002", 3, "WARN"), s("drn-0003", 1, "CRITICAL"), s("drn-0004", 1, "WARN"), s("drn-0005", 2, "CRITICAL")];
    expect(visibleDrones(fleet, { status: new Set(), q: "", hasAlert: false }).map((x) => x.drone_id)).toEqual([
      "drn-0005", "drn-0003", "drn-0002", "drn-0004", "drn-0001",
    ]);
    expect([severityRank("CRITICAL"), severityRank("WARN"), severityRank(undefined)]).toEqual([2, 1, 0]);
  });

  test("keep the matching drones, most alerts first, then by ID", () => {
    const fleet = [d("drn-0003", "ONLINE"), d("drn-0001", "OFFLINE", 1), d("drn-0002", "ONLINE", 2), d("DRN-0100", "UNKNOWN"), d("drn-0001", "ONLINE")];
    const ids = (f: Partial<Parameters<typeof visibleDrones>[1]>) =>
      visibleDrones(fleet, { status: new Set(), q: "", hasAlert: false, ...f }).map((x) => `${x.drone_id}/${x.status}`);
    expect(ids({})).toEqual(["drn-0002/ONLINE", "drn-0001/OFFLINE", "DRN-0100/UNKNOWN", "drn-0001/ONLINE", "drn-0003/ONLINE"]);
    expect(ids({ status: new Set(["ONLINE"]) })).toEqual(["drn-0002/ONLINE", "drn-0001/ONLINE", "drn-0003/ONLINE"]);
    expect(ids({ q: "drn-01" })).toEqual(["DRN-0100/UNKNOWN"]);
    expect(ids({ hasAlert: true })).toEqual(["drn-0002/ONLINE", "drn-0001/OFFLINE"]);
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
