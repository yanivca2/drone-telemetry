import { type APIRequestContext, expect, test } from "@playwright/test";

// The end-to-end smoke test (E13.3), against the whole stack (make up): the
// Fleet Dashboard counts the fleet, an operator acknowledges an alert, and a
// Return to Base and a Set Reporting Interval sent from the Drone Inspector
// reach Completed. CI runs it on every push to main.

const apiUrl = process.env.API_URL ?? "http://localhost:8080";
const controlUrl = process.env.CONTROL_URL ?? "http://localhost:9090";

// Drones other tests and drills pin: left alone.
const pinned = new Set(["drn-0001", "drn-0003", "drn-0005", "drn-0007", "drn-0011", "drn-0012", "drn-0042"]);

type Alert = { alert_id: string; drone_id: string; rule: string; status: string; opened_at: string };

/**
 * An Active alert opened in the last 30 s, so it stays open while the test
 * acknowledges it: anomalous drones overheat every few minutes, and on a
 * freshly seeded stack the Warning drones' alerts are Active too.
 */
async function freshActiveAlert(request: APIRequestContext): Promise<Alert> {
  let alert: Alert | undefined;
  await expect
    .poll(
      async () => {
        const page = (await (await request.get(`${apiUrl}/api/alerts`)).json()) as { alerts: Alert[] };
        alert = page.alerts.find((a) => a.status === "ACTIVE" && !pinned.has(a.drone_id) && Date.now() - Date.parse(a.opened_at) < 30_000);
        return alert !== undefined;
      },
      { message: "an Active alert opened in the last 30 s", timeout: 300_000, intervals: [2_000] },
    )
    .toBe(true);
  return alert!;
}

/** A running nominal drone that can return to base: not charging, with battery to spare. */
async function returnableDrone(request: APIRequestContext): Promise<string> {
  type Drone = { drone_id: string; state: string; scenario: string; flight_status: string; battery_pct: number };
  const { drones } = (await (await request.get(`${controlUrl}/control/drones`)).json()) as { drones: Drone[] };
  const drone = drones.find(
    (d) => d.state === "running" && d.scenario === "nominal" && !pinned.has(d.drone_id) && d.flight_status !== "CHARGING" && d.flight_status !== "RETURNING" && d.battery_pct > 30,
  );
  expect(drone, "a running nominal drone that is not charging or returning").toBeDefined();
  return drone!.drone_id;
}

test("the dashboard counts the fleet, an alert is acknowledged, and Return to Base and Set Reporting Interval complete", async ({ page, request }) => {
  test.setTimeout(420_000);

  await test.step("the Fleet Dashboard counts the fleet", async () => {
    await page.goto("/");
    const online = page.getByRole("region", { name: "Fleet summary" }).getByRole("button", { name: /^Online/ });
    // "992 / 1,010": the fleet's size, then the drones online.
    await expect.poll(async () => Number(/\/ ([\d,]+)/.exec((await online.textContent()) ?? "")?.[1].replace(/,/g, "") ?? 0), { timeout: 15_000 }).toBeGreaterThan(0);
    await expect.poll(async () => Number(/^Online(?:Filtering)?([\d,]+)/.exec((await online.textContent()) ?? "")?.[1].replace(/,/g, "") ?? 0), { timeout: 30_000 }).toBeGreaterThan(0);
    await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });
  });

  await test.step("an Active alert is acknowledged from the alert feed", async () => {
    const alert = await freshActiveAlert(request);
    const label = `${alert.drone_id} ${alert.rule.replace(/_/g, " ")}`;
    const card = page.getByRole("list", { name: "Open alerts" }).getByRole("listitem", { name: label });
    await expect(card).toHaveAttribute("data-status", "ACTIVE", { timeout: 15_000 });
    await card.getByRole("button", { name: `Acknowledge ${label}` }).click();
    await expect(card).toHaveAttribute("data-status", "ACKNOWLEDGED");
    // The server holds it: its API says so, and a reload shows it.
    await expect
      .poll(async () => ((await (await request.get(`${apiUrl}/api/alerts`)).json()) as { alerts: Alert[] }).alerts.find((a) => a.alert_id === alert.alert_id)?.status)
      .toBe("ACKNOWLEDGED");
    await page.reload();
    await expect(page.getByRole("list", { name: "Open alerts" }).getByRole("listitem", { name: label })).toHaveAttribute("data-status", "ACKNOWLEDGED", {
      timeout: 15_000,
    });
  });

  await test.step("Return to Base from the Drone Inspector reaches Completed", async () => {
    const droneId = await returnableDrone(request);
    await page.goto(`/drones/${droneId}`);
    await expect(page.getByRole("heading", { level: 1, name: droneId })).toBeVisible();
    await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });
    await page.getByRole("button", { name: "Return to base", exact: true }).click();
    const command = page.getByRole("list", { name: "Commands" }).getByRole("listitem", { name: "Return to base" }).first();
    // The agent collects it on its next long-poll and reports it done.
    await expect(command).toHaveAttribute("data-status", "COMPLETED", { timeout: 60_000 });
  });

  await test.step("Set Reporting Interval from the Commands card reaches Completed, and the helper shows the new interval", async () => {
    // The same drone, still on its page. Each change is a command of its own;
    // the second puts the interval back, so the fleet is left as found.
    const field = page.getByRole("spinbutton", { name: "Reporting interval" });
    const history = page.getByRole("list", { name: "Commands" });
    for (const seconds of ["2", "1"]) {
      await field.fill(seconds);
      await page.getByRole("button", { name: "Set interval" }).click();
      const command = history.getByRole("listitem", { name: `Set reporting interval to ${seconds} s` }).first();
      await expect(command).toHaveAttribute("data-status", "COMPLETED", { timeout: 60_000 });
      await expect(page.getByText(`Current: ${seconds} s.`)).toBeVisible();
    }
  });
});
