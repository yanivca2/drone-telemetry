import { http, HttpResponse, type RequestHandler } from "msw";

import type { DroneState, FleetSummary } from "@/lib/api";
import { API_URL } from "@/lib/config";

/** The small fleet the default handlers serve. */
export const testDrones: DroneState[] = [
  { kind: "drone", drone_id: "drn-0001", status: "ONLINE", flight_status: "FLYING", battery_pct: 82.4, motor_temp_c: 41.5, open_alerts: 0, last_seen_at: "2026-12-09T10:00:00Z", version: "2026-12-09T10:00:00Z" },
  { kind: "drone", drone_id: "drn-0002", status: "OFFLINE", flight_status: "IDLE", battery_pct: 12, motor_temp_c: 20, open_alerts: 0, last_seen_at: "2026-12-09T09:00:00Z", version: "2026-12-09T10:00:00Z" },
  { kind: "drone", drone_id: "drn-0003", status: "UNKNOWN", open_alerts: 0, version: "2026-12-09T10:00:00Z" },
];

export const testSummary: FleetSummary = { kind: "summary", total: 3, online: 1, offline: 1, unknown: 1, open_alerts: 0, unacknowledged_alerts: 0, at: "2026-12-09T10:00:00Z" };

/**
 * Default REST handlers shared by all component tests: one per server
 * endpoint the dashboard calls. A test can override any of them with
 * `server.use(...)`.
 */
export const handlers: RequestHandler[] = [
  http.get(`${API_URL}/api/drones`, () => HttpResponse.json({ drones: testDrones, next_cursor: null })),
  http.get(`${API_URL}/api/fleet/summary`, () => HttpResponse.json(testSummary)),
  http.get(`${API_URL}/api/logs`, () => HttpResponse.json({ lines: [], next_before: null })),
];
