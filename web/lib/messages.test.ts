import { describe, expect, test } from "vitest";

import { isFleetData } from "./messages";

const drone = { kind: "drone", drone_id: "drn-0001", status: "ONLINE", open_alerts: 1, version: "2026-12-09T10:00:00Z" };
const summary = { kind: "summary", total: 3, online: 1, offline: 1, unknown: 1, open_alerts: 2, unacknowledged_alerts: 1, at: "2026-12-09T10:00:00Z" };

describe("fleet stream messages", () => {
  test("a drone's worst severity is optional, and WARN or CRITICAL", () => {
    expect(isFleetData(drone)).toBe(true);
    expect(isFleetData({ ...drone, worst_severity: "CRITICAL" })).toBe(true);
    expect(isFleetData({ ...drone, worst_severity: "WARN" })).toBe(true);
    expect(isFleetData({ ...drone, worst_severity: "warning" })).toBe(false);
  });

  test("the summary carries open and unacknowledged alert counts", () => {
    expect(isFleetData(summary)).toBe(true);
    expect(isFleetData({ ...summary, unacknowledged_alerts: undefined })).toBe(false);
    expect(isFleetData({ ...summary, open_alerts: 1.5 })).toBe(false);
    expect(isFleetData({ ...summary, open_alerts: undefined, active_alerts: 2 })).toBe(false); // the old shape
  });
});
