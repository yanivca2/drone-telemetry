import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

// Needs the whole stack (make up) with its simulated fleet (DRONE_COUNT,
// 1,000 by default).
const table = (page: import("@playwright/test").Page) => page.getByRole("table", { name: "Drones" });
// The list's first row: drones with alerts sort first, so which drone it is
// depends on the live fleet.
const firstRow = (page: import("@playwright/test").Page) => table(page).getByRole("link").first();

test("the Fleet Dashboard counts the fleet and lists every drone", async ({ page }) => {
  await page.goto("/");
  const tiles = page.getByRole("region", { name: "Fleet summary" });
  await expect(tiles.getByText("Total").locator("+ dd")).not.toHaveText("—", { timeout: 15_000 });
  const total = Number((await tiles.getByText("Total").locator("+ dd").textContent())?.replace(/,/g, ""));
  expect(total).toBeGreaterThan(0);
  // The live fleet comes online within a few seconds.
  await expect.poll(async () => Number((await tiles.getByText("Online").locator("+ dd").textContent())?.replace(/,/g, "")), { timeout: 30_000 }).toBeGreaterThan(0);
  await expect(firstRow(page)).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("heading", { name: /Drones/ })).toContainText(`${total.toLocaleString("en-US")} shown`);
});

test("1,000 rows scroll to the end with only the visible ones in the DOM", async ({ page }) => {
  await page.goto("/");
  await expect(firstRow(page)).toBeVisible({ timeout: 15_000 });
  const count = Number(await table(page).getAttribute("aria-rowcount")) - 1;
  expect(count).toBeGreaterThanOrEqual(1000);

  const scroller = page.getByRole("rowgroup", { name: "Drone rows, scrollable" });
  // Scroll down in steps, as a user would, and time the frames meanwhile.
  const longest = await scroller.evaluate(async (el) => {
    let last = performance.now();
    let worst = 0;
    let running = true;
    const tick = (t: number) => {
      worst = Math.max(worst, t - last);
      last = t;
      if (running) requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
    for (let y = 0; y <= el.scrollHeight; y += el.clientHeight / 2) {
      el.scrollTop = y;
      await new Promise((r) => requestAnimationFrame(r));
    }
    running = false;
    return worst;
  });
  // The list's last row is on screen (the order is the list's own).
  await expect(table(page).locator(`[aria-rowindex="${count + 1}"]`)).toBeVisible();
  const rows = await table(page).getByRole("row").count();
  expect(rows).toBeLessThan(60); // only the visible rows, not 1,000
  expect(longest, "the longest frame while scrolling (ms)").toBeLessThan(200);
});

test("filters live in the URL and a row opens the drone", async ({ page }) => {
  await page.goto("/?q=drn-000");
  await expect(table(page).getByRole("link")).toHaveCount(9, { timeout: 15_000 }); // drn-0001 … drn-0009
  await expect(table(page).getByRole("row").filter({ hasText: "drn-0003" })).toContainText("Online", { timeout: 30_000 });
  await page.getByRole("button", { name: "Online" }).click();
  await expect(page).toHaveURL(/status=online/);
  await expect(page).toHaveURL(/q=drn-000/);

  await page.reload(); // the view comes back as it was
  await expect(page.getByRole("button", { name: "Online" })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("searchbox", { name: "Filter by drone ID" })).toHaveValue("drn-000");

  await table(page).getByRole("row").filter({ hasText: "drn-0003" }).getByText(/Online|Offline|Unknown/).click();
  await expect(page).toHaveURL(/\/drones\/drn-0003$/);
});

test("the ID filter keeps fast typing and follows it in the URL", async ({ page }) => {
  await page.goto("/");
  await expect(firstRow(page)).toBeVisible({ timeout: 15_000 });
  const box = page.getByRole("searchbox", { name: "Filter by drone ID" });
  await box.click();
  await page.keyboard.type("drn-0012", { delay: 20 });
  await expect(box).toHaveValue("drn-0012");
  await expect(page).toHaveURL(/q=drn-0012/);
  await expect(table(page).getByRole("link")).toHaveCount(1);
  await expect(box).toHaveValue("drn-0012");
});

for (const width of [375, 768, 1440]) {
  test(`the dashboard fits a ${width} px screen without accessibility violations`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/");
    await expect(firstRow(page)).toBeVisible({ timeout: 15_000 });
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow).toBeLessThanOrEqual(0);
    const results = await new AxeBuilder({ page }).analyze();
    expect(results.violations).toEqual([]);
  });
}
