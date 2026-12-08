import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import path from "node:path";

import { expect, test } from "@playwright/test";

// A drill: it breaks part of the running stack (make up), so it runs in the
// "drills" project, after the other browser tests and one at a time.
//
// It kills drone drn-0001's C generator inside the simulator container, like
// a crash. The agent reports the lost kernel source as a WARN line, the
// simulator restarts the generator, the agent reconnects with backoff, and
// kernel lines are back on the page within 5 s of the kill.

const deploy = path.resolve(__dirname, "../../deploy");
const compose = ["compose", "--file", path.join(deploy, "docker-compose.yml")];
for (const env of [".env", ".env.local"]) {
  if (existsSync(path.join(deploy, env))) compose.push("--env-file", path.join(deploy, env));
}

function docker(...args: string[]): string {
  return execFileSync("docker", [...compose, ...args], { encoding: "utf8", stdio: "pipe", timeout: 15_000 });
}

const generator = "mockgen .*/drn-0001\\.sock"; // drn-0001's generator, by its socket path

/** Whether drn-0001's generator is running (it may be in its restart delay). */
function generatorRunning(): boolean {
  try {
    docker("exec", "-T", "simulator", "pgrep", "-f", generator);
    return true;
  } catch {
    return false;
  }
}

/** SIGKILL drn-0001's generator only. */
function killGenerator() {
  docker("exec", "-T", "simulator", "pkill", "-KILL", "-f", generator);
}

const millisPer: Record<string, number> = { h: 3_600_000, m: 60_000, s: 1_000, ms: 1, us: 1e-3, "µs": 1e-3, ns: 1e-6 };

/** The outage the agent reports as a Go duration ("812ms", "1.523s", "1m2.5s"), in ms. */
function reconnectMillis(line: string): number {
  const d = /reconnected after ((?:\d+(?:\.\d+)?(?:h|ms|m|s|µs|us|ns))+)/.exec(line)?.[1];
  if (!d) return Number.NaN;
  let total = 0;
  for (const [, n, unit] of d.matchAll(/(\d+(?:\.\d+)?)(h|ms|m|s|µs|us|ns)/g)) total += Number(n) * millisPer[unit];
  return total;
}

test("a killed kernel generator shows a WARN line and logs resume within 5 s", async ({ page }, testInfo) => {
  test.skip(!!process.env.BASE_URL && !process.env.E2E_DOCKER, "needs the local Compose stack (set E2E_DOCKER=1 to force)");
  test.setTimeout(90_000);

  await page.goto("/");
  await expect(page.getByRole("status", { name: "Connection" })).toHaveText("Live", { timeout: 15_000 });
  const lines = page.getByRole("list", { name: "Log lines" }).getByRole("listitem").filter({ hasText: "drn-0001" });
  await expect(lines.first()).toBeVisible({ timeout: 30_000 });

  await expect.poll(generatorRunning, { message: "drn-0001's generator is running", timeout: 10_000 }).toBe(true);
  const killedAt = Date.now();
  killGenerator();
  try {
    // The list is newest first.
    const warn = lines.filter({ hasText: "WARN" }).filter({ hasText: "kernel source disconnected" });
    await expect(warn.first()).toBeVisible({ timeout: 10_000 });

    // The agent reports how long the kernel was gone. Read the line at once:
    // with many drones, the 200-line cap can soon push it out of the list.
    const back = lines.filter({ hasText: /kernel source reconnected after \d/ });
    await expect(back.first()).toBeVisible({ timeout: 10_000 });
    const text = (await back.first().textContent({ timeout: 1_000 })) ?? "";
    const gone = reconnectMillis(text);
    expect(Number.isFinite(gone), `outage parsed from "${text}"`).toBe(true);
    expect(gone, "the agent's own measure of the outage").toBeLessThan(5_000);

    // Then a newer line from drn-0001 that is not the agent's: it sits above
    // the reconnect line. This relies on v0 shipping one batch at a time in
    // order, and on the page not showing the source; revisit with E4 and E7.
    await expect(async () => {
      const texts = await lines.allTextContents();
      const at = texts.findIndex((t) => /kernel source reconnected after/.test(t));
      expect(at, "a line after the reconnect").toBeGreaterThan(0);
      expect(texts.slice(0, at).some((t) => !/kernel source/.test(t))).toBe(true);
    }).toPass({ timeout: 5_000 });
    // Done when: logs resume within 5 s of the kill (plus a second for the
    // trip through server and browser).
    expect(Date.now() - killedAt, "ms from the kill to resumed kernel lines on the page").toBeLessThan(6_000);
  } catch (err) {
    await testInfo.attach("simulator logs", {
      body: docker("logs", "--no-color", "--since", new Date(killedAt - 1_000).toISOString(), "simulator"),
      contentType: "text/plain",
    });
    throw err;
  }
});
