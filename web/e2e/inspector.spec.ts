import { type APIRequestContext, type Page, expect, test } from "@playwright/test";

import { axeViolations } from "./axe";

// Needs the whole stack (make up). Anomalous drones (FLEET_MIX) overheat in
// episodes every 2 to 4 minutes: the motor temperature climbs to about 95 °C
// over 30 s, past the 85 °C motor_overheat threshold, holds, then cools.

const apiUrl = process.env.API_URL ?? "http://localhost:8080";

/**
 * A drone whose motor_overheat alert opened in the last 20 s: an alert stays
 * open for about 75 s of an episode, so it is still open while the test looks.
 */
async function overheatingDrone(request: APIRequestContext): Promise<string> {
  let droneId = "";
  await expect
    .poll(
      async () => {
        const page = (await (await request.get(`${apiUrl}/api/alerts`)).json()) as { alerts: { drone_id: string; rule: string; opened_at: string }[] };
        const fresh = page.alerts.find((a) => a.rule === "motor_overheat" && Date.now() - Date.parse(a.opened_at) < 20_000);
        droneId = fresh?.drone_id ?? "";
        return droneId;
      },
      { message: "a motor_overheat alert opened in the last 20 s", timeout: 300_000, intervals: [2_000] },
    )
    .not.toBe("");
  return droneId;
}

/** The temperature chart's threshold line and the line's segments (split at gaps), in SVG coordinates. */
async function chartGeometry(page: Page) {
  const figure = page.getByRole("figure", { name: "Temperature over the last 15 min" });
  await expect(figure.locator(".recharts-reference-line line")).toHaveAttribute("stroke-dasharray", "6 4");
  return figure.evaluate((el) => {
    const ref = el.querySelector(".recharts-reference-line line")!;
    const d = el.querySelector(".recharts-line-curve")?.getAttribute("d") ?? "";
    const segments = d
      .split("M")
      .filter(Boolean)
      .map((seg) => [...seg.matchAll(/([-\d.]+)[ ,]([-\d.]+)/g)].map((m) => ({ x: Number(m[1]), y: Number(m[2]) })));
    return { thresholdY: Number(ref.getAttribute("y1")), segments };
  });
}

test("an anomalous drone's Inspector shows its temperature climbing past the dashed threshold, with its alert", async ({ page, request }) => {
  test.setTimeout(420_000);
  const droneId = await overheatingDrone(request);
  await page.goto(`/drones/${droneId}`);
  await expect(page.getByRole("heading", { level: 1, name: droneId })).toBeVisible();

  // Its alert, next to the chart, and the breached card: checked first, while
  // the alert is surely open.
  await expect(page.getByRole("list", { name: "Open alerts" }).getByRole("listitem", { name: `${droneId} motor overheat` })).toBeVisible();
  await expect(page.getByRole("list", { name: "Metrics" }).getByRole("listitem", { name: "Motor temperature" })).toHaveAttribute("data-severity", "CRITICAL");
  await expect(page.getByRole("list", { name: "Metrics" }).getByRole("listitem", { name: "Motor temperature" })).toContainText("Critical above 85 °C");
  // The header carries the worst open alert, and the way back to the fleet.
  await expect(page.getByRole("group", { name: "Drone" })).toContainText("Critical · Motor overheat");
  await expect(page.getByRole("link", { name: "← Back to fleet" })).toHaveAttribute("href", "/");

  // The line crosses the dashed 85 °C line going up, within one unbroken
  // stretch: a point below it (larger y) comes before a point above it
  // (smaller y), left to right.
  await expect
    .poll(
      async () => {
        const { thresholdY, segments } = await chartGeometry(page);
        return segments.some((points) => {
          const firstAbove = points.findIndex((p) => p.y < thresholdY);
          return firstAbove > 0 && points.slice(0, firstAbove).some((p) => p.y > thresholdY);
        });
      },
      { message: "the temperature line climbing across the threshold", timeout: 60_000 },
    )
    .toBe(true);
  await expect(page.getByRole("list", { name: "Legend" })).toContainText("Critical: motor overheat > 85 °C");

  // Its live logs, and only its own (dividers, which have no time, aside).
  const lines = page.getByRole("list", { name: "Log lines" }).getByRole("listitem").filter({ hasText: /\d\d:\d\d:\d\d\.\d{3}/ });
  await expect(lines.first()).toBeVisible({ timeout: 30_000 });
  for (const text of await lines.allTextContents()) expect(text).toContain(droneId);
});

for (const theme of ["dark", "light"] as const) {
  test(`the Inspector has no accessibility violations (${theme})`, async ({ page }) => {
    await page.goto("/drones/drn-0001");
    if (theme === "light") await page.getByRole("button", { name: "Light theme" }).click();
    await expect(page.locator("html")).toHaveClass(new RegExp(`\\b${theme}\\b`));
    await expect(page.getByRole("figure", { name: "Temperature over the last 15 min" })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({ timeout: 30_000 });
    expect(await axeViolations(page)).toEqual([]);
  });
}

test("on a wide screen the chart sits beside the alerts; on a phone they stack in the Overview tab, with Return to base in a bottom bar", async ({ page }) => {
  await page.goto("/drones/drn-0001");
  const chart = page.getByRole("heading", { name: "Telemetry" });
  const alerts = page.getByRole("heading", { name: "Alerts" });
  await expect(chart).toBeVisible({ timeout: 15_000 });
  const beside = async () => [(await chart.boundingBox())!, (await alerts.boundingBox())!];
  let [c, a] = await beside();
  expect(a.x).toBeGreaterThan(c.x + c.width);
  await page.setViewportSize({ width: 375, height: 800 });
  const tabs = page.getByRole("tablist", { name: "Sections" });
  await expect(tabs.getByRole("tab", { name: "Overview" })).toHaveAttribute("aria-selected", "true");
  // The alerts come first, the chart under them, both the full width.
  await expect.poll(async () => ((await chart.boundingBox())!.y > (await alerts.boundingBox())!.y ? "stacked" : "beside")).toBe("stacked");
  [c, a] = await beside();
  expect(Math.abs(a.x - c.x)).toBeLessThanOrEqual(4); // each in its own card, both the full width
  const rtb = page.getByRole("button", { name: "Return to base" });
  await expect(rtb).toBeInViewport();
  expect((await rtb.boundingBox())!.height).toBeGreaterThanOrEqual(44);
  await tabs.getByRole("tab", { name: "Commands" }).click();
  await expect(page.getByRole("heading", { name: "Details" })).toBeVisible();
  await expect(page.getByRole("spinbutton", { name: "Reporting interval" })).toBeVisible();
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  expect(overflow).toBeLessThanOrEqual(0);
});

test("an unknown drone gets the not-found page", async ({ page }) => {
  for (const id of ["drn-9999", "not-a-drone!"]) {
    await page.goto(`/drones/${encodeURIComponent(id)}`);
    await expect(page.getByRole("heading", { level: 1, name: "Drone not found" })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole("link", { name: "Back to the fleet" })).toHaveAttribute("href", "/");
  }
});
