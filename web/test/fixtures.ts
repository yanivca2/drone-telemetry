import type { Alert, Command } from "@/lib/api";

const v = (s: number) => `2026-12-09T10:00:${String(s).padStart(2, "0")}Z`;

/** An open motor_overheat alert of drn-0001, with over replacing any field. */
export function alert(id: string, over: Partial<Alert> = {}): Alert {
  return {
    alert_id: id, drone_id: "drn-0001", rule: "motor_overheat", severity: "CRITICAL", status: "ACTIVE",
    opened_at: v(0), acknowledged_at: null, resolved_at: null, first_value: 86, last_value: 90, peak_value: 91,
    breach_count: 2, last_breach_at: v(1), ...over,
  };
}

/** A Pending Return to Base for drn-0001, created at 10:00:00 with a 30 s deadline, with over replacing any field. */
export function command(id: string, over: Partial<Command> = {}): Command {
  return {
    command_id: id, drone_id: "drn-0001", type: "RETURN_TO_BASE", params: {}, status: "PENDING",
    created_at: v(0), expires_at: v(30), delivered_at: null, finished_at: null, detail: null, idempotency_key: null,
    late_result: null, ...over,
  };
}
