import { http, HttpResponse, type RequestHandler } from "msw";

import type { Alert, AlertRule, DroneState, FleetSummary } from "@/lib/api";
import { API_URL } from "@/lib/config";

/** The small fleet the default handlers serve. */
export const testDrones: DroneState[] = [
  { kind: "drone", drone_id: "drn-0001", status: "ONLINE", flight_status: "FLYING", battery_pct: 82.4, motor_temp_c: 41.5, open_alerts: 0, last_seen_at: "2026-12-09T10:00:00Z", version: "2026-12-09T10:00:00Z" },
  { kind: "drone", drone_id: "drn-0002", status: "OFFLINE", flight_status: "IDLE", battery_pct: 12, motor_temp_c: 20, open_alerts: 0, last_seen_at: "2026-12-09T09:00:00Z", version: "2026-12-09T10:00:00Z" },
  { kind: "drone", drone_id: "drn-0003", status: "UNKNOWN", open_alerts: 0, version: "2026-12-09T10:00:00Z" },
];

export const testSummary: FleetSummary = { kind: "summary", total: 3, online: 1, offline: 1, unknown: 1, open_alerts: 0, unacknowledged_alerts: 0, at: "2026-12-09T10:00:00Z" };

/** The design's three alert rules. */
export const testRules: AlertRule[] = [
  { id: "low_battery", metric: "battery_pct", breach: { op: "<", value: 20 }, clear: { op: ">=", value: 25 }, for_ms: 0, severity: "WARN" },
  { id: "motor_overheat", metric: "motor_temp_c", breach: { op: ">", value: 85 }, clear: { op: "<=", value: 80 }, for_ms: 0, severity: "CRITICAL" },
  { id: "weak_signal", metric: "signal_dbm", breach: { op: "<", value: -100 }, clear: { op: ">=", value: -95 }, for_ms: 5000, severity: "WARN" },
];

/** The open alerts the default handlers serve: none. */
export const testAlerts: Alert[] = [];

/**
 * Default REST handlers shared by all component tests: one per server
 * endpoint the dashboard calls. A test can override any of them with
 * `server.use(...)`.
 */
export const handlers: RequestHandler[] = [
  http.get(`${API_URL}/readyz`, () => HttpResponse.json({ status: "ready" })),
  http.get(`${API_URL}/api/drones`, () => HttpResponse.json({ drones: testDrones, next_cursor: null })),
  http.get(`${API_URL}/api/fleet/summary`, () => HttpResponse.json(testSummary)),
  http.get(`${API_URL}/api/logs`, () => HttpResponse.json({ lines: [], next_before: null })),
  http.get(`${API_URL}/api/alerts`, () => HttpResponse.json({ alerts: testAlerts, next_cursor: null })),
  http.get(`${API_URL}/api/alert-rules`, () => HttpResponse.json({ rules: testRules })),
  http.get(`${API_URL}/api/drones/:id`, ({ params }) => {
    const drone = testDrones.find((d) => d.drone_id === params.id);
    return drone
      ? HttpResponse.json({ drone, firmware_ver: "1.0.0", latest: null, alerts: [] })
      : HttpResponse.json({ type: "urn:drone-telemetry:problem:drone-not-found", title: "Drone not found", status: 404 }, { status: 404 });
  }),
  http.get(`${API_URL}/api/drones/:id/commands`, () => HttpResponse.json({ commands: [] })),
  http.get(`${API_URL}/api/drones/:id/telemetry`, ({ params, request }) => {
    const q = new URL(request.url).searchParams;
    return HttpResponse.json({
      drone_id: params.id, metric: q.get("metric"), source: "raw", from: q.get("from"), to: q.get("to"), bucket_ms: 10_000, points: [],
    });
  }),
];
