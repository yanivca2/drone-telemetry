import { describe, expect, test } from "vitest";

import { testRules } from "@/test/msw/handlers";

import { breachLevel, describeThreshold, meets, thresholdsFor } from "./thresholds";

describe("thresholds", () => {
  test("pick a metric's critical and warning breach thresholds from the rules", () => {
    expect(thresholdsFor(testRules, "motor_temp_c")).toEqual({ critical: { op: ">", value: 85 } });
    expect(thresholdsFor(testRules, "battery_pct")).toEqual({ warning: { op: "<", value: 20 } });
    expect(thresholdsFor(undefined, "signal_dbm")).toEqual({});
    // Two rules of one severity: the first stands.
    const two = [...testRules, { ...testRules[1], id: "motor_hot", breach: { op: ">" as const, value: 90 } }];
    expect(thresholdsFor(two, "motor_temp_c").critical).toEqual({ op: ">", value: 85 });
  });

  test("meets compares as the rule says", () => {
    expect(meets(86, { op: ">", value: 85 })).toBe(true);
    expect(meets(85, { op: ">", value: 85 })).toBe(false);
    expect(meets(85, { op: ">=", value: 85 })).toBe(true);
    expect(meets(19, { op: "<", value: 20 })).toBe(true);
    expect(meets(20, { op: "<", value: 20 })).toBe(false);
    expect(meets(20, { op: "<=", value: 20 })).toBe(true);
  });

  test("breachLevel says which threshold a value breaches, the critical one first", () => {
    const t = { critical: { op: ">" as const, value: 85 }, warning: { op: ">" as const, value: 70 } };
    expect(breachLevel(90, t)).toBe("critical");
    expect(breachLevel(75, t)).toBe("warning");
    expect(breachLevel(60, t)).toBeUndefined();
    expect(breachLevel(undefined, t)).toBeUndefined();
    expect(breachLevel(90, {})).toBeUndefined();
  });

  test("describeThreshold reads as words", () => {
    expect(describeThreshold({ op: ">", value: 85 }, " °C")).toBe("above 85 °C");
    expect(describeThreshold({ op: ">=", value: 85 }, " °C")).toBe("above 85 °C");
    expect(describeThreshold({ op: "<", value: 20 }, " %")).toBe("below 20 %");
    expect(describeThreshold({ op: "<=", value: -100 }, " dBm")).toBe("below -100 dBm");
  });
});
