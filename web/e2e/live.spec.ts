import { expect, test } from "@playwright/test";

import { recordLogLines } from "./logLines";

// Needs the whole stack (make up): the simulated drones' kernel logs travel
// through the agents and the server to this page. A row reads time, drone,
// source, level and message run together, so "drn-0042kernel" marks one.
test("dashboard shows kernel log lines arriving from the simulated drones", async ({ page }) => {
  const recorded = await recordLogLines(page, /drn-\d+kernel/);
  await page.goto("/");

  await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });
  await page.getByRole("button", { name: "Open logs" }).click(); // the docked logs start closed; rows mount once open
  await expect.poll(async () => (await recorded()).length, { message: "a kernel line", timeout: 30_000 }).toBeGreaterThan(0);
});

// E3.2: the drone model's values change every second. The dashboard shows a
// drone's telemetry only in its Inspector (one drone per subscription), so
// the test opens its own socket from the page, subscribes to drn-0001's
// telemetry, and checks the frames' rhythm and values. Like the Inspector's
// cards, it leaves out late frames the server classes as history.
test("drn-0001's telemetry follows the drone model, one frame a second", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });
  const apiUrl = process.env.API_URL ?? "http://localhost:8080";
  const frames = await page.evaluate(async (wsUrl) => {
    const got: { timestamp: string; battery_pct: number; status: string; class: string; location: { lat: number; lon: number } }[] = [];
    const ws = new WebSocket(wsUrl);
    await new Promise((resolve, reject) => {
      ws.onopen = resolve;
      ws.onerror = reject;
    });
    ws.send(JSON.stringify({ type: "subscribe", sub: "t", stream: "telemetry", filter: { drone_id: "drn-0001" } }));
    ws.onmessage = (e) => {
      const m = JSON.parse(String(e.data));
      if (m.type === "event" && m.sub === "t" && m.data.class !== "history") got.push(m.data);
    };
    await new Promise((r) => setTimeout(r, 6_000));
    ws.close();
    return got;
  }, apiUrl.replace(/^http/, "ws") + "/ws");

  expect(frames.length, "drn-0001 frames in 6 s").toBeGreaterThanOrEqual(4);
  // Each frame is new (no duplicates), one telemetry interval (1 s) apart.
  const times = [...new Set(frames.map((f) => Date.parse(f.timestamp)))].sort((a, b) => a - b);
  const gaps = times.slice(1).map((t, i) => t - times[i]);
  for (const gap of gaps) expect(gap, "gap between frames (ms)").toBeGreaterThanOrEqual(800);
  expect(Math.min(...gaps)).toBeLessThanOrEqual(1_200);
  // Plausible values: a battery percentage, a position in the Netherlands, and values that move.
  for (const f of frames) {
    expect(["current", "stale"]).toContain(f.class);
    expect(f.battery_pct).toBeGreaterThanOrEqual(0);
    expect(f.battery_pct).toBeLessThanOrEqual(100);
    expect(f.location.lat).toBeGreaterThan(50.7);
    expect(f.location.lat).toBeLessThan(53.4);
    expect(f.location.lon).toBeGreaterThan(3.3);
    expect(f.location.lon).toBeLessThan(7.2);
  }
  expect(new Set(frames.map((f) => `${f.battery_pct}|${f.location.lat}|${f.location.lon}`)).size).toBeGreaterThan(1);
});
