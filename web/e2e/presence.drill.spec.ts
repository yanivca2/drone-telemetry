import { expect, test } from "@playwright/test";

// The presence drill in the browser (E6.7): a drone killed through the
// simulator's control API turns Offline in the Fleet Dashboard by itself,
// and Online again once revived. It uses a drone of its own, so it never
// meets tests/e2e/presence.sh's.
const control = process.env.CONTROL_URL ?? "http://localhost:9090";
const drone = process.env.BROWSER_DRONE ?? "drn-0011";

test(`${drone} goes Offline when killed and comes back Online when revived`, async ({ page, request }) => {
  test.setTimeout(90_000);
  await page.goto(`/?q=${drone}`);
  const row = page.getByRole("table", { name: "Drones" }).getByRole("row").filter({ hasText: drone });
  await expect(row).toContainText("Online", { timeout: 30_000 });

  try {
    expect((await request.post(`${control}/control/drones/${drone}/kill`)).ok()).toBe(true);
    // OFFLINE_AFTER (10 s) + one sweep, then a delta within 250 ms.
    await expect(row).toContainText("Offline", { timeout: 15_000 });
    await expect(page.getByRole("region", { name: "Fleet summary" }).getByRole("button", { name: /^Offline/ })).not.toHaveText(/^Offline0$/);
  } finally {
    await request.post(`${control}/control/drones/${drone}/revive`);
  }
  await expect(row).toContainText("Online", { timeout: 20_000 });
});
