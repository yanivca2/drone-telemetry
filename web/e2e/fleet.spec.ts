import { expect, test } from "@playwright/test";

import { axeViolations } from "./axe";

// Needs the whole stack (make up) with its simulated fleet (DRONE_COUNT,
// 1,000 by default).
const table = (page: import("@playwright/test").Page) => page.getByRole("table", { name: "Drones" });
// The table's first row: drones with alerts sort first, so which drone it is
// depends on the live fleet.
const firstRow = (page: import("@playwright/test").Page) => table(page).getByRole("link").first();
/** A KPI card's count: its first number. */
const count = async (page: import("@playwright/test").Page, card: RegExp) => {
  const text = (await page.getByRole("region", { name: "Fleet summary" }).getByRole("button", { name: card }).textContent()) ?? "";
  return Number(/(\d[\d,]*)/.exec(text.replace(/^[^\d—]*/, ""))?.[1].replace(/,/g, "") ?? NaN);
};

test("the Fleet Dashboard counts the fleet and lists every drone, 12 a page", async ({ page }) => {
  await page.goto("/");
  const online = page.getByRole("region", { name: "Fleet summary" }).getByRole("button", { name: /^Online/ });
  await expect(online).toContainText("/", { timeout: 15_000 }); // "992 / 1,010"
  const total = Number(/\/ ([\d,]+)/.exec((await online.textContent()) ?? "")?.[1].replace(/,/g, ""));
  expect(total).toBeGreaterThan(0);
  // The live fleet comes online within a few seconds.
  await expect.poll(() => count(page, /^Online/), { timeout: 30_000 }).toBeGreaterThan(0);
  await expect(firstRow(page)).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText(`${total.toLocaleString("en-US")} of ${total.toLocaleString("en-US")}`)).toBeVisible();
  // A page of 12 rows, so the log panel shares the screen, and the pager walks the rest.
  expect(Number(await table(page).getAttribute("aria-rowcount")) - 1).toBe(total);
  await expect(table(page).getByRole("row")).toHaveCount(13);
  await expect(page.getByText(`1–12 of ${total.toLocaleString("en-US")}`)).toBeVisible();
  await page.getByRole("button", { name: "Next" }).click();
  await expect(page.getByText(`13–24 of ${total.toLocaleString("en-US")}`)).toBeVisible();
  await expect(table(page).getByRole("row").nth(1)).toHaveAttribute("aria-rowindex", "14");
  // The table and the log panel are both on a desktop screen.
  await expect(page.getByRole("region", { name: "Logs" })).toBeInViewport();
});

test("the KPI cards filter the table, the filter lives in the URL, and a row opens the drone", async ({ page }) => {
  await page.goto("/?q=drn-000");
  await expect(table(page).getByRole("link")).toHaveCount(9, { timeout: 15_000 }); // drn-0001 … drn-0009
  await expect(table(page).getByRole("row").filter({ hasText: "drn-0003" })).toContainText("Online", { timeout: 30_000 });
  const onlineCard = page.getByRole("region", { name: "Fleet summary" }).getByRole("button", { name: /^Online/ });
  await onlineCard.click();
  await expect(page).toHaveURL(/status=online/);
  await expect(page).toHaveURL(/q=drn-000/);
  await expect(onlineCard).toHaveAttribute("aria-pressed", "true");
  await expect(onlineCard).toContainText("Filtering");

  await page.reload(); // the view comes back as it was
  await expect(onlineCard).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("searchbox", { name: "Filter by drone ID" })).toHaveValue("drn-000");
  // The filter's badge clears it.
  await page.getByRole("button", { name: "Clear filter: Online" }).click();
  await expect(page).not.toHaveURL(/status=online/);
  await expect(onlineCard).toHaveAttribute("aria-pressed", "false");

  await table(page).getByRole("row").filter({ hasText: "drn-0003" }).getByText(/Online|Offline|Unknown/).click();
  await expect(page).toHaveURL(/\/drones\/drn-0003$/);
});

test("the Motor °C header sorts the table, and the Alert column names each drone's alert", async ({ page }) => {
  await page.goto("/");
  await expect(firstRow(page)).toBeVisible({ timeout: 15_000 });
  // The seed opens alerts: the first rows carry an alert type, not a count.
  await expect(table(page).getByRole("row").nth(1).getByText(/Overheat|Low battery|Weak signal/)).toBeVisible({ timeout: 30_000 });
  await page.getByRole("columnheader", { name: /Motor °C/ }).getByRole("button").click();
  await expect(page.getByRole("columnheader", { name: /Motor °C/ })).toHaveAttribute("aria-sort", "descending");
  const temps = await table(page).getByRole("row").locator("td:nth-of-type(3)").allTextContents();
  const values = temps.map((t) => Number(t.replace(/[^\d.]/g, ""))).filter((v) => !Number.isNaN(v));
  expect(values.length).toBeGreaterThan(10);
  for (let i = 1; i < values.length; i++) expect(values[i]).toBeLessThanOrEqual(values[i - 1]);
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
    if (width < 768) {
      // A phone: the table is a list of cards in the Drones tab.
      await page.getByRole("tab", { name: "Drones" }).click();
      await expect(page.getByRole("list", { name: "Drones" }).getByRole("link").first()).toBeVisible({ timeout: 15_000 });
    } else {
      await expect(firstRow(page)).toBeVisible({ timeout: 15_000 });
    }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow).toBeLessThanOrEqual(0);
    expect(await axeViolations(page)).toEqual([]);
  });
}

test("the log panel is docked to the bottom, open until closed, and remembers the choice; the columns stand on their own; the alert groups show every row and fold together", async ({ page }) => {
  await page.goto("/");
  const dock = page.getByRole("region", { name: "Logs" });
  await expect(dock).toHaveAttribute("data-variant", "docked");
  const viewport = page.viewportSize()!;
  const box = (await dock.boundingBox())!;
  expect(Math.round(box.y + box.height)).toBe(viewport.height); // fixed to the bottom of the viewport
  expect(Math.round(box.width)).toBe(viewport.width); // full width
  const toggle = dock.getByRole("button", { name: "Logs", exact: true });
  await expect(toggle).toHaveAttribute("aria-expanded", "true"); // open from the first visit: the live log view shows without a click
  await expect(dock.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({ timeout: 30_000 });
  await toggle.click(); // closed to a bar
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await page.reload(); // the choice is remembered
  await expect(dock.getByRole("button", { name: "Logs", exact: true })).toHaveAttribute("aria-expanded", "false");
  await dock.getByRole("button", { name: "Open logs" }).click();
  await expect(dock.getByRole("button", { name: "Logs", exact: true })).toHaveAttribute("aria-expanded", "true");
  await page.reload();
  await expect(dock.getByRole("button", { name: "Logs", exact: true })).toHaveAttribute("aria-expanded", "true");

  // The drones and alerts cards are top-aligned, each as tall as its content, with no scrollbar of their own.
  const drones = page.getByRole("region", { name: "Drones", exact: true });
  const alerts = page.getByRole("region", { name: "Alerts", exact: true }); // each accordion panel is a region too
  await expect(alerts.getByRole("listitem", { name: /^drn-/ }).first()).toBeVisible({ timeout: 30_000 });
  const [dronesBox, alertsBox] = await Promise.all([drones.boundingBox(), alerts.boundingBox()]);
  expect(Math.round(dronesBox!.y)).toBe(Math.round(alertsBox!.y));
  expect(Math.round(dronesBox!.height)).not.toBe(Math.round(alertsBox!.height)); // neither stretches to the other
  for (const card of [drones, alerts]) expect(await card.evaluate((el) => el.scrollHeight <= el.clientHeight + 1)).toBe(true);

  // Every alert row shows, and the panel's count is the KPI card's.
  await expect(page.getByRole("button", { name: /more$/ })).toHaveCount(0);
  const kpi = page.getByRole("region", { name: "Fleet summary" }).getByRole("button", { name: /^Open alerts/ });
  const num = (s: string | null) => Number((s ?? "").replaceAll(",", ""));
  // The value, its breakdown and the panel's count, read together and polled: under a live fleet the feed changes between reads.
  await expect
    .poll(async () => {
      const [value, aside, panel] = await Promise.all([kpi.locator("span.tabular-nums").first().textContent(), kpi.getByText(/critical/).textContent(), alerts.getByText(/^[\d,]+ open$/).textContent()]);
      const [, critical, warning] = aside?.match(/^([\d,]+) critical · ([\d,]+) warning$/) ?? [];
      const counts = { open: num(value), breakdown: num(critical) + num(warning), panel: num(panel?.replace(/ open$/, "") ?? null) };
      return { ...counts, consistent: counts.open === counts.breakdown && counts.open === counts.panel };
    })
    .toEqual(expect.objectContaining({ consistent: true }));
  const groups = alerts.getByRole("button", { name: /\d+ alerts?$/ });
  await expect(groups.first()).toHaveAttribute("aria-expanded", "true");
  await page.getByRole("button", { name: "Collapse all" }).click();
  await expect(alerts.getByRole("listitem", { name: /^drn-/ })).toHaveCount(0);
  await expect(groups.first()).toHaveAttribute("aria-expanded", "false");
  await page.getByRole("button", { name: "Expand all" }).click();
  await expect(alerts.getByRole("listitem", { name: /^drn-/ }).first()).toBeVisible();
});

test("on a phone the dashboard has Alerts, Drones and Logs tabs; the cards sort and load more", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  const tabs = page.getByRole("tablist", { name: "Sections" });
  await expect(tabs.getByRole("tab", { name: /^Alerts/ })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("list", { name: "Open alerts" })).toBeVisible({ timeout: 30_000 });
  await tabs.getByRole("tab", { name: "Drones" }).click();
  const cards = page.getByRole("list", { name: "Drones" }).getByRole("link");
  await expect(cards).toHaveCount(12, { timeout: 15_000 });
  await page.getByRole("button", { name: /^Sort: Alerts/ }).click();
  await expect(page.getByRole("button", { name: /^Sort: Temp/ })).toBeVisible();
  await page.getByRole("button", { name: "Load more" }).click();
  await expect(cards).toHaveCount(24);
  // Every tap target is at least 44 px tall.
  for (const box of await Promise.all((await cards.all()).slice(0, 5).map((c) => c.boundingBox()))) expect(box!.height).toBeGreaterThanOrEqual(44);
  await tabs.getByRole("tab", { name: "Logs" }).click();
  await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({ timeout: 30_000 });
});
