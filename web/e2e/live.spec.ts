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

// E3.2: the telemetry card follows the drone models, so its values change
// every second. It shows whichever drone of the fleet reported last.
test("telemetry card shows the drone model's values changing every second", async ({ page }) => {
  // With the full fleet, the card rarely shows the same drone twice a second
  // apart, so also record drn-0001's frames as they reach the page, on the
  // page's own socket, to check its 1 s cadence.
  await page.addInitScript(() => {
    const times: string[] = [];
    (window as unknown as { droneFrames: string[] }).droneFrames = times;
    const Native = window.WebSocket;
    window.WebSocket = class extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        this.addEventListener("message", (e: MessageEvent) => {
          try {
            const m = JSON.parse(String(e.data));
            if (m.stream === "telemetry" && m.data?.drone_id === "drn-0001") times.push(m.data.timestamp);
          } catch {
            // not JSON: not ours
          }
        });
      }
    };
  });
  await page.goto("/");
  const card = page.getByRole("region", { name: "Latest telemetry" });
  const value = (term: string) => card.locator(`dt:text-is("${term}") + dd`);
  await expect(value("Updated")).toBeVisible({ timeout: 30_000 });

  // A new frame from each drone every second. The card shows whichever drone
  // of the fleet (E3.3) reported last, and agents send in batches (E4.3), so
  // frames of different drones arrive in no set order; sample the card for a
  // while and check each drone's own frames instead: they are whole telemetry
  // intervals (1 s) apart, and some come one interval apart. A frame
  // delivered twice (a retried batch) counts once.
  const day = 86_400_000;
  const millis = (s: string) => {
    const [h, m, sec] = s.split(":").map(Number);
    return ((h * 60 + m) * 60 + sec) * 1000;
  };
  // The card's drone and frame time, read together so they belong to one frame.
  const shown = () =>
    card.evaluate((el) => {
      const updated = [...el.querySelectorAll("dt")].find((dt) => dt.textContent === "Updated");
      const id = [...el.querySelectorAll("*")].find((n) => n.children.length === 0 && /^drn-\d{4}$/.test(n.textContent ?? ""));
      return [id?.textContent ?? "", updated?.nextElementSibling?.textContent ?? ""] as const;
    });
  const frames = new Map<string, Set<number>>(); // each drone's distinct frame times
  for (const end = Date.now() + 5_000; Date.now() < end; await page.waitForTimeout(50)) {
    const [id, updated] = await shown();
    if (!frames.has(id)) frames.set(id, new Set());
    frames.get(id)!.add(millis(updated));
  }
  const gaps = [...frames.values()].flatMap((times) => {
    const sorted = [...times].sort((a, b) => a - b);
    // Modulo a day, so a run across midnight still steps forward.
    return sorted.slice(1).map((t, i) => (t - sorted[i] + day) % day);
  });
  expect(gaps.length).toBeGreaterThan(0);
  for (const gap of gaps) {
    const off = gap % 1000;
    expect(Math.min(off, 1000 - off), `gap of ${gap} ms`).toBeLessThanOrEqual(200);
  }
  // drn-0001's own frames come one telemetry interval apart.
  const own = await page.evaluate(() => (window as unknown as { droneFrames: string[] }).droneFrames.map((t) => Date.parse(t)));
  const ownGaps = [...new Set(own)].sort((a, b) => a - b).flatMap((t, i, all) => (i ? [t - all[i - 1]] : []));
  expect(ownGaps.length, "drn-0001 frames seen").toBeGreaterThan(0);
  expect(Math.min(...ownGaps)).toBeGreaterThanOrEqual(800);
  expect(Math.min(...ownGaps)).toBeLessThanOrEqual(1_200);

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
