import { expect, type Page, test } from "@playwright/test";

import type { Alert, Command, DroneState, FleetSummary } from "../lib/api";
import { testRules } from "../test/msw/handlers";
import { axeScan } from "./axe";

/**
 * Screenshot tests of the Fleet Dashboard and the Drone Inspector at phone,
 * tablet and desktop widths (web dashboard design, "Responsive layout"),
 * against mocked API data: every REST call is answered here and the live
 * socket stays open and silent, so the pages show exactly this data. The
 * browser's clock is fixed, so "ago" times hold still; what still moves
 * (the live log area) is masked. Each page also passes an accessibility scan
 * at each width.
 *
 * The first run writes the baselines (`pnpm e2e --update-snapshots`); they
 * are platform-specific (macOS ones are kept next to this file) and the API
 * the dashboard calls is API_URL (default http://localhost:8080).
 */

const now = new Date("2026-12-10T12:00:00Z");
const at = (secondsAgo: number) => new Date(now.getTime() - secondsAgo * 1000).toISOString();

const drones: DroneState[] = [
  { kind: "drone", drone_id: "drn-0007", status: "ONLINE", flight_status: "FLYING", battery_pct: 12, motor_temp_c: 95, open_alerts: 2, worst_severity: "CRITICAL", last_seen_at: at(1), version: at(1) },
  { kind: "drone", drone_id: "drn-0013", status: "ONLINE", flight_status: "RETURNING", battery_pct: 12, motor_temp_c: 94.6, open_alerts: 2, worst_severity: "CRITICAL", last_seen_at: at(1), version: at(1) },
  { kind: "drone", drone_id: "drn-0001", status: "ONLINE", flight_status: "FLYING", battery_pct: 82.4, motor_temp_c: 57.3, open_alerts: 0, last_seen_at: at(1), version: at(1) },
  { kind: "drone", drone_id: "drn-0002", status: "ONLINE", flight_status: "CHARGING", battery_pct: 64.1, motor_temp_c: 21.2, open_alerts: 0, last_seen_at: at(2), version: at(2) },
  { kind: "drone", drone_id: "drn-0003", status: "ONLINE", flight_status: "IDLE", battery_pct: 100, motor_temp_c: 20.4, open_alerts: 0, last_seen_at: at(1), version: at(1) },
  { kind: "drone", drone_id: "drn-0004", status: "UNKNOWN", open_alerts: 0, version: at(30) },
  { kind: "drone", drone_id: "drn-9001", status: "OFFLINE", flight_status: "FLYING", battery_pct: 33.9, motor_temp_c: 38.1, open_alerts: 0, last_seen_at: at(5400), version: at(30) },
  { kind: "drone", drone_id: "drn-9002", status: "OFFLINE", flight_status: "RETURNING", battery_pct: 28.4, motor_temp_c: 51.7, open_alerts: 0, last_seen_at: at(5700), version: at(30) },
];

const summary: FleetSummary = { kind: "summary", total: 1010, online: 997, offline: 12, unknown: 1, open_alerts: 6, unacknowledged_alerts: 3, at: now.toISOString() };

const alert = (id: string, droneId: string, rule: string, over: Partial<Alert>): Alert => ({
  alert_id: id, drone_id: droneId, rule, severity: "WARN", status: "ACTIVE", opened_at: at(100), acknowledged_at: null, resolved_at: null,
  first_value: 0, last_value: 0, peak_value: 0, breach_count: 90, last_breach_at: at(1), version: at(1), ...over,
});
const alerts: Alert[] = [
  alert("00000000-0000-4000-8000-000000000001", "drn-0007", "motor_overheat", { severity: "CRITICAL", first_value: 85.9, last_value: 95, peak_value: 95 }),
  alert("00000000-0000-4000-8000-000000000002", "drn-0007", "low_battery", { status: "ACKNOWLEDGED", acknowledged_at: at(80), first_value: 18.7, last_value: 12, peak_value: 12, opened_at: at(110) }),
  alert("00000000-0000-4000-8000-000000000003", "drn-0013", "motor_overheat", { severity: "CRITICAL", first_value: 86.1, last_value: 94.6, peak_value: 95 }),
];

const command = (id: string, over: Partial<Command>): Command => ({
  command_id: id, drone_id: "drn-0007", type: "RETURN_TO_BASE", params: {}, status: "COMPLETED", created_at: at(3600), expires_at: at(3570),
  delivered_at: at(3599), finished_at: at(3598), detail: "", idempotency_key: null, late_result: null, ...over,
});
const commands: Command[] = [
  command("00000000-0000-4000-8000-0000000000c1", { type: "SET_REPORTING_INTERVAL", params: { interval_ms: 1000 }, created_at: at(600), expires_at: at(570), delivered_at: at(599), finished_at: at(598) }),
  command("00000000-0000-4000-8000-0000000000c2", { status: "FAILED", detail: "already charging at base", created_at: at(1800), expires_at: at(1770), delivered_at: at(1799), finished_at: at(1799) }),
  command("00000000-0000-4000-8000-0000000000c3", {}),
];

const latest = {
  boot_id: "6f1c1f5e-0000-4000-8000-000000000007", seq: 86399, timestamp: at(1), location: { lat: 52.3702, lon: 4.8952 },
  battery_pct: 12, signal_dbm: -72.4, motor_temp_c: 95, status: "FLYING",
};

/** A smooth, fixed series for the chart: a steady rise to the breach. */
function history(url: URL) {
  const metric = url.searchParams.get("metric") ?? "battery_pct";
  const from = new Date(url.searchParams.get("from") ?? at(900)).getTime();
  const to = new Date(url.searchParams.get("to") ?? now.toISOString()).getTime();
  const step = 10_000;
  const points = [];
  for (let t = from - (from % step), i = 0; t < to; t += step, i++) {
    const x = i / ((to - from) / step);
    const avg = metric === "motor_temp_c" ? 55 + 40 * x : metric === "signal_dbm" ? -70 - 4 * Math.sin(i / 6) : 30 - 18 * x;
    points.push({ t: new Date(t).toISOString(), avg, min: avg - 1.5, max: avg + 1.5, samples: 10 });
  }
  return { drone_id: "drn-0007", metric, source: "raw", from: new Date(from).toISOString(), to: new Date(to).toISOString(), bucket_ms: step, points };
}

/** The server the dashboard was built to call (NEXT_PUBLIC_API_URL). */
const apiOrigin = new URL(process.env.API_URL ?? "http://localhost:8080").origin;

/**
 * Answers the dashboard's REST calls with the data above, and keeps its
 * socket open with only heartbeats on it, so it stays Live and never
 * reconnects.
 */
async function mockServer(page: Page) {
  await page.clock.setFixedTime(now);
  await page.routeWebSocket((url) => url.pathname === "/ws", (ws) => {
    let seq = 0;
    const beat = setInterval(() => ws.send(JSON.stringify({ type: "heartbeat", seq: ++seq })), 5000);
    ws.onClose(() => clearInterval(beat));
  });
  await page.route((url) => url.origin === apiOrigin, async (route) => {
    const url = new URL(route.request().url());
    const json = (body: unknown) => route.fulfill({ json: body });
    switch (true) {
      case url.pathname === "/readyz":
        return json({ status: "ready" });
      case url.pathname === "/api/fleet/summary":
        return json(summary);
      case url.pathname === "/api/drones":
        return json({ drones, next_cursor: null });
      case url.pathname === "/api/alerts":
        return json({ alerts, next_cursor: null });
      case url.pathname === "/api/alert-rules":
        return json({ rules: testRules });
      case url.pathname === "/api/logs":
        return json({ lines: [], next_before: null });
      case url.pathname === "/api/drones/drn-0007":
        return json({ drone: drones[0], firmware_ver: "0.1.0", latest, alerts: alerts.slice(0, 2) });
      case url.pathname === "/api/drones/drn-0007/commands":
        return json({ commands });
      case url.pathname === "/api/drones/drn-0007/telemetry":
        return json(history(url));
      default:
        return route.fulfill({ status: 404, json: { type: "urn:drone-telemetry:problem:not-found", title: "Not found", status: 404 } });
    }
  });
}

const widths = [
  { name: "phone", width: 375, height: 812 },
  { name: "tablet", width: 768, height: 1024 },
  { name: "desktop", width: 1440, height: 900 },
];

for (const { name, width, height } of widths) {
  test.describe(`at ${width} px (${name})`, () => {
    test.use({ viewport: { width, height } });

    test("the Fleet Dashboard", async ({ page }) => {
      await mockServer(page);
      await page.goto("/");
      await expect(page).toHaveTitle("Fleet Dashboard · Drone Fleet");
      await expect(page.getByRole("region", { name: "Fleet summary" })).toContainText("1,010");
      await expect(page.getByRole("list", { name: "Open alerts" }).getByRole("listitem", { name: /^drn-/ })).toHaveCount(3);
      // On a phone the drones are a tab of cards; wider, the table is on the page.
      if (width < 768) await expect(page.getByRole("tab", { name: "Drones" })).toBeVisible();
      else await expect(page.getByRole("link", { name: "drn-9002" })).toBeVisible();
      await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live");
      expect((await axeScan(page).analyze()).violations).toEqual([]);
      await expect(page).toHaveScreenshot(`fleet-${name}.png`, {
        fullPage: true,
        mask: [page.getByRole("region", { name: "Logs" })],
        animations: "disabled",
      });
    });

    test("the Drone Inspector", async ({ page }) => {
      await mockServer(page);
      await page.goto("/drones/drn-0007");
      await expect(page).toHaveTitle("drn-0007 · Drone Fleet");
      await expect(page.getByRole("heading", { name: "drn-0007", level: 1 })).toBeVisible();
      await expect(page.getByRole("list", { name: "Open alerts" }).getByRole("listitem", { name: /^drn-/ })).toHaveCount(2);
      await expect(page.locator("figure .recharts-surface")).toBeVisible();
      // The command history sits in the Commands tab on a phone.
      if (width < 768) await expect(page.getByRole("tab", { name: "Commands" })).toBeVisible();
      else await expect(page.getByText("already charging at base")).toBeVisible();
      expect((await axeScan(page).analyze()).violations).toEqual([]);
      await expect(page).toHaveScreenshot(`inspector-${name}.png`, {
        fullPage: true,
        mask: [page.getByRole("region", { name: "Logs" })],
        animations: "disabled",
      });
    });
  });
}
