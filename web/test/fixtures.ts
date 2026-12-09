import type { Alert } from "@/lib/api";

const v = (s: number) => `2026-12-09T10:00:${String(s).padStart(2, "0")}Z`;

/** An open motor_overheat alert of drn-0001, with over replacing any field. */
export function alert(id: string, over: Partial<Alert> = {}): Alert {
  return {
    alert_id: id, drone_id: "drn-0001", rule: "motor_overheat", severity: "CRITICAL", status: "ACTIVE",
    opened_at: v(0), acknowledged_at: null, resolved_at: null, first_value: 86, last_value: 90, peak_value: 91,
    breach_count: 2, last_breach_at: v(1), ...over,
  };
}
