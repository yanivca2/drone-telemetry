import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import path from "node:path";

import { expect, test } from "@playwright/test";

// A drill: it breaks part of the running stack (make up), so it runs in the
// "drills" project, after the other browser tests and one at a time.
//
// The database outage (E11.3): PostgreSQL stops for 30 s. The server keeps
// live state in memory, /readyz reports degraded and the dashboard shows
// "Live data may be delayed"; once PostgreSQL is back, the writer catches
// up, /readyz is ready again and the banner clears, with no manual step and
// no restart of the server.

const server = process.env.SERVER_URL ?? "http://localhost:8080";
// A nominal drone (under the default SIM_SEED and FLEET_MIX) whose last batch
// shows ingest still applying live state.
const drone = process.env.OUTAGE_DRONE ?? "drn-0012";
const outageMs = Number(process.env.DB_OUTAGE_MS ?? 30_000);

const deploy = path.resolve(__dirname, "../../deploy");
const compose = ["compose", "--file", path.join(deploy, "docker-compose.yml")];
for (const env of [".env", ".env.local"]) {
  if (existsSync(path.join(deploy, env))) compose.push("--env-file", path.join(deploy, env));
}

function docker(...args: string[]): string {
  return execFileSync("docker", args, { encoding: "utf8", stdio: "pipe", timeout: 60_000 }).trim();
}

/** When the server's container last started: a restart would change it. */
function serverStartedAt(): string {
  const id = docker(...compose, "ps", "-q", "server");
  return docker("inspect", "--format", "{{.State.StartedAt}}", id);
}

test("a 30 s database outage shows the delayed-data banner, keeps live state, and recovers by itself", async ({ page, request }) => {
  test.setTimeout(outageMs + 300_000);
  await page.goto("/");
  const banner = page.getByRole("status", { name: "Server health" });
  // A drill before this one may have left the writer catching up.
  await expect(banner).toBeEmpty({ timeout: 60_000 });
  await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 30_000 });
  const started = serverStartedAt();

  const stoppedAt = Date.now();
  try {
    docker(...compose, "stop", "postgres");
    // A failed ping (every HEALTH_CHECK_INTERVAL, 2 s) or flush, then the
    // dashboard's next look (every NEXT_PUBLIC_HEALTH_POLL_MS, 5 s).
    await expect(banner).toHaveText("Live data may be delayed", { timeout: 20_000 });
    // The banner may come from a failed flush before a ping has failed.
    await expect
      .poll(async () => {
        const readyz = await request.get(`${server}/readyz`);
        return [readyz.status(), ((await readyz.json()) as { reasons?: string[] }).reasons ?? []];
      }, { timeout: 10_000 })
      .toEqual([503, expect.arrayContaining(["database unreachable"])]);

    // Late in the outage, live state still comes from ingest, in memory: the
    // drone's last batch is seconds old, and drones are still Online.
    await page.waitForTimeout(Math.max(0, outageMs - 5_000 - (Date.now() - stoppedAt)));
    const lastSeen = async () =>
      Date.parse(((await (await request.get(`${server}/api/drones/${drone}`)).json()) as { drone: { last_seen_at: string } }).drone.last_seen_at);
    const before = await lastSeen();
    await expect.poll(lastSeen, { timeout: 10_000 }).toBeGreaterThan(before);
    const summary = (await (await request.get(`${server}/api/fleet/summary`)).json()) as { online: number };
    expect(summary.online).toBeGreaterThan(0);
    await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live");

    await page.waitForTimeout(Math.max(0, outageMs - (Date.now() - stoppedAt)));
  } finally {
    docker(...compose, "start", "postgres");
  }

  // The pool reconnects and the writer drains its queue; the agents resend
  // what ingest refused meanwhile. The banner gives way to the (visually
  // hidden) word that live data is up to date again.
  await expect(banner).toHaveText("Live data is up to date", { timeout: 120_000 });
  expect((await request.get(`${server}/readyz`)).status()).toBe(200);
  expect(serverStartedAt(), "the server restarted").toBe(started);
});
