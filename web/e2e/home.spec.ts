import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

// The app is dark by default, with a light theme behind the top bar's toggle.
// Each run sets the theme the way a user does, checks it applied, then scans
// the populated dashboard, so the coloured log levels are checked too.
for (const theme of ["dark", "light"] as const) {
  test(`app shell and home page have no accessibility violations once live (${theme})`, async ({ page }) => {
    await page.goto("/");

    await expect(page.getByRole("heading", { level: 1, name: "Fleet Dashboard" })).toBeVisible();
    await expect(page.locator("html")).toHaveClass(/\bdark\b/);
    const toggle = page.getByRole("button", { name: "Light theme" });
    await expect(toggle).toHaveAttribute("aria-pressed", "false");
    if (theme === "light") {
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-pressed", "true");
    }
    await expect(page.locator("html")).toHaveClass(new RegExp(`\\b${theme}\\b`));

    await expect(page.getByRole("status", { name: "Connection" })).toHaveText("Live", { timeout: 15_000 });
    await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({
      timeout: 30_000,
    });

    const results = await new AxeBuilder({ page }).analyze();
    expect(results.violations).toEqual([]);
  });
}

test("the light theme survives a reload", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Light theme" }).click();
  await page.reload();
  await expect(page.locator("html")).toHaveClass(/\blight\b/);
  await expect(page.getByRole("button", { name: "Light theme" })).toHaveAttribute("aria-pressed", "true");
});

test("drone ID search opens the drone's page", async ({ page }) => {
  await page.goto("/");
  const search = page.getByRole("searchbox", { name: "Drone ID", exact: true });
  await search.fill("drn-0042");
  await search.press("Enter");

  await expect(page).toHaveURL(/\/drones\/drn-0042$/);
  await expect(page.getByRole("heading", { level: 1, name: "drn-0042" })).toBeVisible();
  // The app's one live socket stays connected across pages.
  await expect(page.getByRole("status", { name: "Connection" })).toHaveText("Live", { timeout: 15_000 });

  await page.goBack();
  await expect(page.getByRole("status", { name: "Connection" })).toHaveText("Live", { timeout: 15_000 });
});

// Phone, tablet and desktop widths: the top bar keeps every control on screen
// and the page never scrolls sideways.
for (const width of [375, 768, 1440]) {
  test(`top bar fits a ${width} px screen`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    await page.goto("/");

    for (const control of [
      page.getByRole("link", { name: "Drone Fleet" }),
      page.getByRole("searchbox", { name: "Drone ID", exact: true }),
      page.getByRole("status", { name: "Connection" }),
      page.getByRole("button", { name: "Light theme" }),
    ]) {
      await expect(control).toBeInViewport();
    }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow).toBeLessThanOrEqual(0);
  });
}
