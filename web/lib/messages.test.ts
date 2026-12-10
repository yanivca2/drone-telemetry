import { describe, expect, test } from "vitest";

import { alert, command } from "@/test/fixtures";

import { isAlertEvent, isCommandEvent, isEventData, isFleetData } from "./messages";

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

describe("alerts stream messages", () => {
  const e = { ...alert("a1", { version: "2026-12-09T10:00:05Z" }), kind: "alert", event: "opened" };
  test("an alert event carries the whole alert", () => {
    expect(isAlertEvent(e)).toBe(true);
    expect(isEventData("alerts", e)).toBe(true);
    expect(isAlertEvent({ ...e, version: undefined })).toBe(true); // unchanged since the server started
    expect(isAlertEvent({ ...e, acknowledged_at: "2026-12-09T10:01:00Z", resolved_at: "2026-12-09T10:02:00Z", status: "RESOLVED", event: "resolved" })).toBe(true);
  });

  test("anything less is refused", () => {
    for (const bad of [
      { ...e, kind: "drone" },
      { ...e, event: "deleted" },
      { ...e, status: "OPEN" },
      { ...e, severity: "INFO" },
      { ...e, peak_value: "91" },
      { ...e, breach_count: 1.5 },
      { ...e, acknowledged_at: 5 },
      { ...e, resolved_at: undefined },
      { ...e, alert_id: undefined },
      { ...e, version: 3 },
      "alert",
    ]) {
      expect(isAlertEvent(bad)).toBe(false);
    }
  });
});

describe("commands stream messages", () => {
  test("a command event is a command with kind command", () => {
    const e = { ...command("c1"), kind: "command" };
    expect(isCommandEvent(e)).toBe(true);
    expect(isEventData("commands", e)).toBe(true);
    const done = { ...e, status: "FAILED", type: "SET_REPORTING_INTERVAL", params: { interval_ms: 500 }, delivered_at: "x", finished_at: "y", detail: "expired", idempotency_key: "k" };
    expect(isCommandEvent(done)).toBe(true);
    const late = { ...e, status: "TIMED_OUT", late_result: { state: "failed", detail: "expired", received_at: "z" } };
    expect(isCommandEvent(late)).toBe(true);
  });

  test("anything else is refused", () => {
    const e = { ...command("c1"), kind: "command" };
    for (const bad of [
      { ...e, kind: "alert" },
      { ...e, command_id: 1 },
      { ...e, drone_id: undefined },
      { ...e, type: "LAND" },
      { ...e, params: null },
      { ...e, params: { interval_ms: 1.5 } },
      { ...e, status: "DONE" },
      { ...e, created_at: 0 },
      { ...e, expires_at: undefined },
      { ...e, delivered_at: undefined },
      { ...e, finished_at: 5 },
      { ...e, detail: undefined },
      { ...e, idempotency_key: 1 },
      { ...e, late_result: undefined },
      { ...e, late_result: { state: "done", received_at: "z" } },
      { ...e, late_result: { state: "completed" } },
      { ...e, late_result: { state: "completed", received_at: "z", detail: 1 } },
      "command",
    ]) {
      expect(isCommandEvent(bad)).toBe(false);
    }
  });
});

describe("telemetry stream messages", () => {
  const frame = {
    drone_id: "drn-0001",
    boot_id: "b1",
    seq: 3,
    timestamp: "2026-12-09T10:00:00Z",
    location: { lat: 52, lon: 5 },
    battery_pct: 80,
    signal_dbm: -60,
    motor_temp_c: 40,
    status: "FLYING",
  };

  test("a frame carries the server's class", () => {
    for (const c of ["current", "stale", "history"]) expect(isEventData("telemetry", { ...frame, class: c })).toBe(true);
  });

  test("a frame without a known class is refused", () => {
    for (const bad of [frame, { ...frame, class: "late" }, { ...frame, class: 1 }]) expect(isEventData("telemetry", bad)).toBe(false);
  });
});
