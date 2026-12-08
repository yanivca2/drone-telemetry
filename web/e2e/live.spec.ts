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

// E3.2: the telemetry card follows the drone model, so its values change
// every second (only drn-0001 sends telemetry until the fleet arrives in E3.3).
test("telemetry card shows the drone model's values changing every second", async ({ page }) => {
  await page.goto("/");
  const card = page.getByRole("region", { name: "Latest telemetry" });
  const value = (term: string) => card.locator(`dt:text-is("${term}") + dd`);
  await expect(value("Updated")).toBeVisible({ timeout: 30_000 });

  // A new frame every second: consecutive frame times (HH:MM:SS.mmm) are at
  // most about a second apart. With a fleet (E3.3) the card shows whichever
  // drone reported last, so steps can be shorter, but never longer.
  const millis = (s: string | null) => {
    const [h, m, sec] = (s ?? "").split(":").map(Number);
    return ((h * 60 + m) * 60 + sec) * 1000;
  };
  for (let i = 0; i < 3; i++) {
    const before = await value("Updated").textContent();
    await expect(value("Updated")).not.toHaveText(before ?? "", { timeout: 2_500 });
    const step = millis(await value("Updated").textContent()) - millis(before);
    expect(step).toBeGreaterThan(0);
    expect(step).toBeLessThanOrEqual(1_500);
  }

  // Measured values move too, and are plausible: a battery percentage and a
  // position in the Netherlands.
  const measured = async () =>
    Promise.all(["Status", "Battery", "Motor temperature", "Signal", "Location"].map((t) => value(t).textContent()));
  const first = (await measured()).join("|");
  await expect.poll(async () => (await measured()).join("|"), { timeout: 15_000 }).not.toBe(first);
  await expect(value("Battery")).toHaveText(/^\d{1,3}\.\d%$/);
  const [lat, lon] = ((await value("Location").textContent()) ?? "").split(", ").map(Number);
  expect(lat).toBeGreaterThan(50.7);
  expect(lat).toBeLessThan(53.4);
  expect(lon).toBeGreaterThan(3.3);
  expect(lon).toBeLessThan(7.2);
});
