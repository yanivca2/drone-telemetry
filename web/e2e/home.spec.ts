import { expect, test } from "@playwright/test";

import { axeViolations } from "./axe";

// The app is dark by default, with a light theme behind the top bar's toggle.
// Each run sets the theme the way a user does, checks it applied, then scans
// the populated dashboard, so the coloured log levels are checked too.
for (const theme of ["dark", "light"] as const) {
  test(`app shell and home page have no accessibility violations once live (${theme})`, async ({ page }) => {
    await page.goto("/");

    await expect(page.getByRole("heading", { level: 1, name: "Fleet" })).toBeVisible();
    await expect(page.locator("html")).toHaveClass(/\bdark\b/);
    const toggle = page.getByRole("button", { name: "Light theme" });
    await expect(toggle).toHaveAttribute("aria-pressed", "false");
    if (theme === "light") {
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-pressed", "true");
    }
    await expect(page.locator("html")).toHaveClass(new RegExp(`\\b${theme}\\b`));

    await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });
    await page.getByRole("button", { name: "Open logs" }).click(); // the docked logs start closed
    await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({
      timeout: 30_000,
    });

    expect(await axeViolations(page)).toEqual([]);
  });
}

test("the light theme survives a reload", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Light theme" }).click();
  await page.reload();
  await expect(page.locator("html")).toHaveClass(/\blight\b/);
  await expect(page.getByRole("button", { name: "Light theme" })).toHaveAttribute("aria-pressed", "true");
});

test("the ⌘K search lists drones and opens the chosen one's page; its actions filter the dashboard", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Search drones…" }).click();
  const search = page.getByRole("combobox", { name: "Search drones" });
  await expect(search).toBeFocused();
  await search.fill("drn-004");
  const results = page.getByRole("listbox", { name: "Results" });
  await expect(results.getByRole("option", { name: /^drn-0042/ })).toBeVisible({ timeout: 15_000 });
  await expect(results.getByRole("option", { name: /^Show logs for/ })).toBeVisible();
  await search.fill("drn-0042");
  await search.press("Enter");

  await expect(page).toHaveURL(/\/drones\/drn-0042$/);
  await expect(page.getByRole("heading", { level: 1, name: "drn-0042" })).toBeVisible();
  // The app's one live socket stays connected across pages.
  await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });

  // The keyboard opens it too, from any page.
  await page.keyboard.press(process.platform === "darwin" ? "Meta+k" : "Control+k");
  await search.fill("drn-00");
  await results.getByRole("option", { name: /^Filter table to IDs containing/ }).click();
  await expect(page).toHaveURL(/\/\?q=drn-00$/);
  await expect(page.getByRole("searchbox", { name: "Filter by drone ID" })).toHaveValue("drn-00", { timeout: 15_000 });

  await page.goBack();
  await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });
});

// Phone, tablet and desktop widths: the top bar keeps every control on screen
// and the page never scrolls sideways.
for (const width of [375, 768, 1440]) {
  test(`top bar fits a ${width} px screen`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    await page.goto("/");

    for (const control of [
      page.getByRole("link", { name: "Drone Fleet" }),
      width < 768 ? page.getByRole("button", { name: "Search drones" }) : page.getByRole("button", { name: "Search drones…" }),
      page.getByRole("status", { name: "Connection" }),
      page.getByRole("button", { name: "Light theme" }),
    ]) {
      await expect(control).toBeInViewport();
    }
    // On a phone every button in the bar is a 44 px tap target.
    if (width < 768) {
      for (const button of [page.getByRole("button", { name: "Search drones" }), page.getByRole("button", { name: "Light theme" })]) {
        expect((await button.boundingBox())!.height).toBeGreaterThanOrEqual(44);
      }
    }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow).toBeLessThanOrEqual(0);
  });
}
