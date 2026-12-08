import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

// TODO(E6.0): the theme becomes an app setting (dark by default, light behind
// a toggle). Then switch it the way the app does and check it applied, instead
// of emulating the system colour scheme, or both runs will scan the same theme.
for (const colorScheme of ["light", "dark"] as const) {
  test(`home page has no accessibility violations once live (${colorScheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/");

    await expect(page.getByRole("heading", { level: 1, name: "Drone Fleet" })).toBeVisible();
    // Scan the populated dashboard, so the coloured log levels are checked too.
    await expect(page.getByRole("status", { name: "Connection" })).toHaveText("Live", { timeout: 15_000 });
    await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({
      timeout: 30_000,
    });

    const results = await new AxeBuilder({ page }).analyze();
    expect(results.violations).toEqual([]);
  });
}
