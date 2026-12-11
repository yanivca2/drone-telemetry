import { describe, expect, test } from "vitest";

import { alert } from "@/test/fixtures";

import type { Alert } from "./api";
import type { AlertEvent } from "./messages";
import { alertTypeName, alertTypeShort, applyEvents, compareAlerts, countOpen, type FeedAlert, formatReading, mergeSnapshot, ruleLabel } from "./useAlerts";
import { testRules } from "@/test/msw/handlers";

const v = (s: number) => `2026-12-09T10:00:${String(s).padStart(2, "0")}Z`;


const ev = (event: AlertEvent["event"], a: Alert): AlertEvent => ({ ...a, kind: "alert", event });
const ids = (m: ReadonlyMap<string, FeedAlert>) => [...m.keys()].sort();

describe("alert feed merging", () => {
  test("events keep the newer copy; a resolved alert stays to fade out; a replaced one leaves", () => {
    let feed = applyEvents(undefined, [ev("opened", alert("a1", { version: v(1) }))], 1000, 5000);
    feed = applyEvents(feed, [ev("updated", alert("a1", { version: v(0), last_value: 1 }))], 1001, 5000); // older
    expect(feed.get("a1")?.last_value).toBe(90);
    feed = applyEvents(feed, [ev("updated", alert("a1", { version: v(2), last_value: 95 })), ev("opened", alert("a2", { version: v(2) }))], 1002, 5000);
    expect(feed.get("a1")).toMatchObject({ last_value: 95, seenAt: 1002, leaveAt: undefined });
    feed = applyEvents(feed, [ev("resolved", alert("a1", { version: v(3), status: "RESOLVED" }))], 1003, 5000);
    expect(feed.get("a1")).toMatchObject({ status: "RESOLVED", leaveAt: 6003 });
    feed = applyEvents(feed, [ev("replaced", alert("a2")), ev("replaced", alert("a9"))], 1004, 5000);
    expect(ids(feed)).toEqual(["a1"]);
    // Nothing changed: the same map.
    expect(applyEvents(feed, [ev("updated", alert("a1", { version: v(0) }))], 1005, 5000)).toBe(feed);
    // An event always beats a copy without a version (unchanged since the server started).
    const unversioned = mergeSnapshot(undefined, [alert("a3")], 0);
    expect(applyEvents(unversioned, [ev("acknowledged", alert("a3", { version: v(1), status: "ACKNOWLEDGED" }))], 1, 5000).get("a3")?.status).toBe("ACKNOWLEDGED");
  });

  test("a snapshot says what is open, except what changed after it was asked for, and what is fading out", () => {
    const feed = new Map<string, FeedAlert>([
      ["old", { ...alert("old", { version: v(1) }), seenAt: 500 }], // resolved meanwhile: the snapshot no longer has it
      ["new", { ...alert("new", { version: v(5) }), seenAt: 1500 }], // opened after the request went out
      ["fading", { ...alert("fading", { version: v(5), status: "RESOLVED" }), seenAt: 500, leaveAt: 9000 }],
      ["both", { ...alert("both", { version: v(5), last_value: 99 }), seenAt: 500 }],
      ["stale", { ...alert("stale", { version: v(1), last_value: 1 }), seenAt: 500 }],
    ]);
    const merged = mergeSnapshot(feed, [alert("both", { version: v(4) }), alert("stale", { version: v(4), last_value: 2 }), alert("fresh")], 1000);
    expect(ids(merged)).toEqual(["both", "fading", "fresh", "new", "stale"]);
    expect(merged.get("both")?.last_value).toBe(99); // the cache's copy is newer
    expect(merged.get("stale")?.last_value).toBe(2); // the snapshot's is
  });

  test("an alert replaced after the snapshot was asked for stays out of it", () => {
    const snapshot = [alert("gone"), alert("kept")];
    const replaced = new Map([["gone", 1500], ["kept", 500]]); // kept was replaced long before: a new copy is real
    expect(ids(mergeSnapshot(undefined, snapshot, 1000, replaced))).toEqual(["kept"]);
  });

  test("most severe first, then newest, then by ID", () => {
    const list = [
      alert("w-old", { severity: "WARN", opened_at: v(1) }),
      alert("c-old", { opened_at: v(1) }),
      alert("w-new", { severity: "WARN", opened_at: v(5) }),
      alert("c-new-b", { opened_at: v(5) }),
      alert("c-new-a", { opened_at: v(5) }),
    ];
    expect(list.sort(compareAlerts).map((a) => a.alert_id)).toEqual(["c-new-a", "c-new-b", "c-old", "w-new", "w-old"]);
  });

  test("countOpen counts the Active and Acknowledged alerts by severity, leaving out those fading out", () => {
    expect(countOpen(undefined)).toBeUndefined();
    expect(countOpen([])).toEqual({ open: 0, critical: 0, warning: 0 });
    const list = [alert("a"), alert("b", { status: "ACKNOWLEDGED" }), alert("c", { severity: "WARN", status: "ACKNOWLEDGED" }), alert("d", { severity: "WARN", status: "RESOLVED" })];
    expect(countOpen(list)).toEqual({ open: 3, critical: 2, warning: 1 });
  });

  test("rules read as words, readings with their unit", () => {
    expect(ruleLabel("motor_overheat")).toBe("motor overheat");
    expect([alertTypeName("motor_overheat"), alertTypeShort("motor_overheat")]).toEqual(["Motor overheat", "Overheat"]);
    expect([alertTypeName("low_battery"), alertTypeShort("weak_signal")]).toEqual(["Low battery", "Weak signal"]);
    expect([alertTypeName("gps_degraded"), alertTypeShort("gps_degraded")]).toEqual(["Gps degraded", "Gps degraded"]); // a rule the dashboard does not know
    expect(formatReading(92.44, "motor_overheat", testRules)).toBe("92.4 °C");
    expect(formatReading(12, "low_battery", testRules)).toBe("12.0%");
    expect(formatReading(-104.2, "weak_signal", testRules)).toBe("-104.2 dBm");
    expect(formatReading(5, "altitude", testRules)).toBe("5.0");
    expect(formatReading(5, "motor_overheat", undefined)).toBe("5.0");
  });
});
