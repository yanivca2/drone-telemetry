import { expect, test } from "@playwright/test";

// The log storm drill in the browser (E7.5). The Fleet Dashboard's live log
// view tails the whole fleet while drones storm through the simulator's
// control API (log rate x50 for 10 s, renewed every 10 s). The fleet-wide
// stream is capped at WS_LOG_RATE lines a second, so the view gets a steady
// flood plus "lines skipped" dividers. It must stay responsive, keep a
// bounded number of rows in the DOM, and its JavaScript heap, measured after
// a forced garbage collection, must return to within 20% of where it
// started once the ring is full.
//
// STORM_SECONDS sets how long the storm runs: 300 (5 minutes) by default,
// 120 in make e2e. Numbers from a run are in tests/e2e/README.md.
const control = process.env.CONTROL_URL ?? "http://localhost:9090";
const stormSeconds = Number(process.env.STORM_SECONDS ?? 300);
// Drones no other drill kills or watches (they use drn-0001 to drn-0042).
const stormDrones = Array.from({ length: 20 }, (_, i) => `drn-${String(i + 101).padStart(4, "0")}`);
const warmupSeconds = 30; // 5,000 lines at 200 a second fill the ring in 25 s
const maxRows = 60; // the visible rows plus overscan, as in the component test

/** What the page records while recording is on (see the init script). */
type Probe = {
  /** Frames by the time since the previous one, in 1 ms bins; the last bin holds 99 ms and more. */
  bins: number[];
  frames: number;
  maxGapMs: number;
  longTasks: number;
  longestTaskMs: number;
  dividers: number;
  maxRows: number;
};

test("the live log view stays responsive with flat memory through a log storm", async ({ page, request }, testInfo) => {
  test.setTimeout((warmupSeconds + stormSeconds + 120) * 1000);

  // In the page: frame gaps (time between animation frames) in a fixed-size
  // histogram, so the probe does not grow the heap it helps measure; long
  // tasks (50 ms or more on the main thread); dividers as they mount; and the
  // most rows the list ever held.
  await page.addInitScript(() => {
    const probe = { bins: new Array<number>(100).fill(0), frames: 0, maxGapMs: 0, longTasks: 0, longestTaskMs: 0, dividers: 0, maxRows: 0, recording: false };
    (window as unknown as { probe: typeof probe }).probe = probe;
    let last = 0;
    const frame = (t: number) => {
      if (probe.recording && last) {
        const gap = t - last;
        probe.bins[Math.min(99, Math.floor(gap))]++;
        probe.frames++;
        probe.maxGapMs = Math.max(probe.maxGapMs, gap);
      }
      last = t;
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
    new PerformanceObserver((list) => {
      if (!probe.recording) return;
      for (const e of list.getEntries()) {
        probe.longTasks++;
        probe.longestTaskMs = Math.max(probe.longestTaskMs, e.duration);
      }
    }).observe({ type: "longtask", buffered: false });
    new MutationObserver((records) => {
      for (const r of records) {
        for (const node of r.addedNodes) {
          if (probe.recording && node instanceof HTMLElement && node.querySelector('[role="separator"]') && node.closest('ol[aria-label="Log lines"]')) probe.dividers++;
        }
      }
      const rows = document.querySelectorAll('ol[aria-label="Log lines"] > li').length;
      probe.maxRows = Math.max(probe.maxRows, rows);
    }).observe(document, { childList: true, subtree: true });
  });
  const probe = () => page.evaluate(() => (window as unknown as { probe: Probe }).probe);
  const recording = (on: boolean) => page.evaluate((on) => ((window as unknown as { probe: { recording: boolean } }).probe.recording = on), on);

  await page.goto("/");
  await expect(page.getByRole("status", { name: "Connection" })).toHaveText("Live", { timeout: 15_000 });
  await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({ timeout: 30_000 });

  const cdp = await page.context().newCDPSession(page);
  /** The JS heap in bytes, after a forced garbage collection. */
  const heap = async () => {
    await cdp.send("HeapProfiler.collectGarbage");
    await cdp.send("HeapProfiler.collectGarbage");
    return (await cdp.send("Runtime.getHeapUsage")).usedSize;
  };
  /** Storms every storm drone; a refused burst fails the drill. */
  const storm = async () => {
    const answers = await Promise.all(stormDrones.map((d) => request.post(`${control}/control/drones/${d}/burst`)));
    answers.forEach((res, i) => expect(res.ok(), `burst of ${stormDrones[i]}: HTTP ${res.status()}`).toBe(true));
  };

  // Warm up: storm already, and let the ring fill before taking the baseline.
  await storm();
  await page.waitForTimeout(warmupSeconds * 1000);
  const start = await heap();
  await recording(true);

  const end = Date.now() + stormSeconds * 1000;
  const rowSamples: number[] = [];
  while (Date.now() < end) {
    await storm();
    rowSamples.push(await page.getByRole("list", { name: "Log lines" }).getByRole("listitem").count());
    await page.waitForTimeout(Math.min(10_000, Math.max(0, end - Date.now())));
  }
  await recording(false);

  // Responsive at the end of the storm: Pause shows within a second, and the
  // counter is counting the stream's lines within two.
  const clickedAt = Date.now();
  await page.getByRole("button", { name: "Pause" }).click();
  await expect(page.getByText(/^\d[\d,]* new lines?$/)).toBeVisible({ timeout: 1_000 });
  const pauseMs = Date.now() - clickedAt;
  await expect(page.getByText(/^[1-9][\d,]* new lines?$/)).toBeVisible({ timeout: 2_000 });
  await page.getByRole("button", { name: "Resume" }).click();

  const finish = await heap();
  const p = await probe();
  /** The smallest gap (ms, to the bin) that q of all frames came within. */
  const pct = (q: number) => {
    let seen = 0;
    for (let ms = 0; ms < p.bins.length; ms++) {
      seen += p.bins[ms];
      if (seen >= q * p.frames) return ms + 1;
    }
    return p.bins.length;
  };
  const result = {
    stormSeconds,
    heapStartMB: +(start / 2 ** 20).toFixed(1),
    heapEndMB: +(finish / 2 ** 20).toFixed(1),
    heapChangePct: +((100 * (finish - start)) / start).toFixed(1),
    frames: p.frames,
    framesWithin17ms: +((100 * p.bins.slice(0, 17).reduce((a, b) => a + b, 0)) / p.frames).toFixed(2),
    framesWithin25ms: +((100 * p.bins.slice(0, 25).reduce((a, b) => a + b, 0)) / p.frames).toFixed(2),
    frameP95ms: pct(0.95),
    frameMaxMs: +p.maxGapMs.toFixed(1),
    longTasks: p.longTasks,
    longestTaskMs: Math.round(p.longestTaskMs),
    maxRows: p.maxRows,
    rowSamples: `${Math.min(...rowSamples)}–${Math.max(...rowSamples)}`,
    dividersPerSecond: +(p.dividers / stormSeconds).toFixed(2),
    pauseMs,
  };
  console.log("log storm:", JSON.stringify(result));
  await testInfo.attach("log storm numbers", { body: JSON.stringify(result, null, 2), contentType: "application/json" });

  expect(p.dividers, "skipped dividers shown").toBeGreaterThan(0);
  expect(p.maxRows, "most rows in the DOM").toBeLessThanOrEqual(maxRows);
  expect(finish, `heap ${result.heapStartMB} MB → ${result.heapEndMB} MB`).toBeLessThanOrEqual(start * 1.2);
  // The frame budget (web dashboard design, "Testing"): no main-thread task
  // of 50 ms or more, and 95% of frames within 25 ms of the one before (60 Hz
  // is 16.7 ms; the slack keeps a busy CI machine from failing the drill).
  expect(p.longTasks, `long tasks (longest ${result.longestTaskMs} ms)`).toBe(0);
  expect(result.frameP95ms, "95th percentile time between frames (ms)").toBeLessThanOrEqual(25);
});
