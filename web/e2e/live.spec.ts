import { expect, test } from "@playwright/test";

// Needs the whole stack (make up): the simulated drone's kernel logs travel
// through the agent and the server to this page. Other drones may be sending
// too, so look for drn-0001's lines rather than assuming the newest is ours.
test("dashboard shows kernel log lines arriving from the simulated drone", async ({ page }) => {
  await page.goto("/");

  await expect(page.getByRole("status", { name: "Connection" })).toHaveText("Live", { timeout: 15_000 });
  const ours = page
    .getByRole("list", { name: "Log lines" })
    .getByRole("listitem")
    .filter({ hasText: "drn-0001" });
  await expect(ours.first()).toBeVisible({ timeout: 30_000 });

  const card = page.getByRole("region", { name: "Latest telemetry" });
  await expect(card.getByText(/^drn-\d{4}$/)).toBeVisible({ timeout: 15_000 });
});
