import type { AlertRule, Metric } from "./api";

/** A rule's breach threshold: the comparison a reading must meet to breach it. */
export type Threshold = AlertRule["breach"];

/** The thresholds of one metric, from the server's rules: the critical and the warning one, where a rule exists. */
export type MetricThresholds = { critical?: Threshold; warning?: Threshold };

/**
 * The breach thresholds of metric among rules, by severity. The dashboard
 * marks a value against them; the server's alert engine stays the judge
 * (its hysteresis and `for` are not applied here).
 */
export function thresholdsFor(rules: AlertRule[] | undefined, metric: Metric): MetricThresholds {
  const out: MetricThresholds = {};
  for (const r of rules ?? []) {
    if (r.metric !== metric) continue;
    if (r.severity === "CRITICAL") out.critical ??= r.breach;
    else out.warning ??= r.breach;
  }
  return out;
}

/** Whether value meets threshold. */
export function meets(value: number, t: Threshold): boolean {
  switch (t.op) {
    case "<":
      return value < t.value;
    case "<=":
      return value <= t.value;
    case ">":
      return value > t.value;
    case ">=":
      return value >= t.value;
  }
}

/** Which of the thresholds value breaches: the critical one first. */
export function breachLevel(value: number | undefined, t: MetricThresholds): "critical" | "warning" | undefined {
  if (value === undefined) return undefined;
  if (t.critical && meets(value, t.critical)) return "critical";
  if (t.warning && meets(value, t.warning)) return "warning";
  return undefined;
}

/** A threshold as words: "above 85 °C", "below 20 %". */
export function describeThreshold(t: Threshold, unit: string): string {
  const side = t.op === "<" || t.op === "<=" ? "below" : "above";
  return `${side} ${t.value}${unit}`;
}

/** The unit of each metric, with the space the value takes before it. */
export const metricUnits: Record<Metric, string> = { battery_pct: " %", motor_temp_c: " °C", signal_dbm: " dBm" };
