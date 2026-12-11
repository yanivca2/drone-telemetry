import { expect, test } from "@playwright/test";

// The log storm drill in the browser (E7.5). The Fleet Dashboard's live log
// view tails the whole fleet while drones storm through the simulator's
// control API (log rate x250 for 10 s, renewed every 10 s). The fleet-wide
// stream is capped at WS_LOG_RATE lines a second. The fleet alone sends the
// view, at its default of WARN and up, about half that; with the storm it is
// about three times the cap, so the view gets a steady flood and skips
// continuously: it shows its rate line all storm long, not "lines skipped"
// dividers. It must stay responsive and keep a bounded number of rows in the
// DOM, and its memory must not grow:
//
// - After the storm, the JavaScript heap, event listeners and DOM nodes are
//   sampled after a forced garbage collection once a minute. The plateau is
//   the mean of the first two samples. The last heap sample is no more than
//   3 MB above it, the last listener and node counts no more than 25%. With
//   more than three samples, none of the three may trend upwards either.
// - The storm leaves nothing behind once the log view is left. The baseline
//   is the not-found page after the warm-up, reached in-app (a reload would
//   wipe any leak). Next.js keeps the routes left behind mounted but hidden
//   (cacheComponents), so the hidden dashboard, ring full, is part of it.
//   Going back to the dashboard, storming, and leaving again must give
//   exactly the same event listeners outside the hidden dashboard (window,
//   document, the shell, sockets: where a leaked handler would sit), its
//   own listeners within 20%, the page's DOM nodes within 10%, and the heap within
//   3 MB. On leaving, the page holds the same subscriptions as at the
//   baseline, and no log line arrives.
//
// STORM_SECONDS sets how long the storm runs: 300 (5 minutes) by default,
// 120 in make e2e. QUIET_SAMPLES sets how many post-storm samples are taken,
// a minute apart: 10 by default, 3 in make e2e. Numbers from a run, and why
// the checks are bounds and trends, are in tests/e2e/README.md.
const control = process.env.CONTROL_URL ?? "http://localhost:9090";
const stormSeconds = Number(process.env.STORM_SECONDS ?? 300);
// Drones no other drill kills or watches (they use drn-0001 to drn-0042).
const stormDrones = Array.from({ length: 20 }, (_, i) => `drn-${String(i + 101).padStart(4, "0")}`);
const warmupSeconds = 30; // storming, 5,000 lines at 200 a second fill the ring in 25 s
const maxRows = 60; // the visible rows plus overscan, as in the component test
const quietSamples = Math.max(3, Number(process.env.QUIET_SAMPLES ?? 10));
const maxRiseBytes = 3 * 2 ** 20; // the final heap over the plateau
const maxCountRise = 1.25; // the final listener and node counts over the plateau
// Trends, checked with more than three samples: per minute.
const maxSlope = { heap: 250 * 2 ** 10, listeners: 15, nodes: 150 };
// On the not-found page, after the storm against before it.
const awayPage = "/drones/no-such-drone";
const maxAwayHeapBytes = 3 * 2 ** 20;
// The hidden dashboard's own listeners follow how many rows it showed when
// hidden (25 to 35), so they get more room than the page's DOM nodes.
const maxAwayChange = { hiddenListeners: 0.2, nodes: 0.1 };

/** The least-squares slope of ys over xs. */
function slope(xs: number[], ys: number[]): number {
  const n = xs.length;
  const mx = xs.reduce((a, b) => a + b, 0) / n;
  const my = ys.reduce((a, b) => a + b, 0) / n;
  const num = xs.reduce((a, x, i) => a + (x - mx) * (ys[i] - my), 0);
  const den = xs.reduce((a, x) => a + (x - mx) ** 2, 0);
  return den === 0 ? 0 : num / den;
}

/** The longest animation frame seen while recording, and the scripts in it. */
type LongFrame = { ms: number; blockingMs: number; styleAndLayoutMs: number; scripts: string[] };
/** A Long Animation Frames entry, as far as the probe reads it (not in TypeScript's DOM types yet). */
type LoAF = {
  duration: number;
  blockingDuration: number;
  styleAndLayoutDuration: number;
  scripts: { invokerType: string; invoker: string; sourceFunctionName: string; sourceURL: string; sourceCharPosition: number; duration: number; forcedStyleAndLayoutDuration: number }[];
};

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
  longestFrame: LongFrame | null;
};

test("the live log view stays responsive with flat memory through a log storm", async ({ page, request }, testInfo) => {
  test.setTimeout((warmupSeconds + stormSeconds + quietSamples * 60 + 120) * 1000);

  // In the page: frame gaps (time between animation frames) in a fixed-size
  // histogram, so the probe does not grow the heap it helps measure; long
  // tasks (50 ms or more on the main thread), and the longest animation frame
  // with what ran in it (Long Animation Frames: which script, how long), to
  // explain a long task when one shows; dividers as they mount; and the most
  // rows the list ever held.
  await page.addInitScript(() => {
    const probe = { bins: new Array<number>(100).fill(0), frames: 0, maxGapMs: 0, longTasks: 0, longestTaskMs: 0, dividers: 0, maxRows: 0, recording: false, longestFrame: null as LongFrame | null };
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
    new PerformanceObserver((list) => {
      if (!probe.recording) return;
      for (const e of list.getEntries() as unknown as LoAF[]) {
        if (probe.longestFrame && e.duration <= probe.longestFrame.ms) continue;
        probe.longestFrame = {
          ms: Math.round(e.duration),
          blockingMs: Math.round(e.blockingDuration),
          styleAndLayoutMs: Math.round(e.styleAndLayoutDuration),
          scripts: e.scripts.map((s) => `${s.invokerType} ${s.invoker} ${s.sourceFunctionName}@${s.sourceURL.split("/").pop()}:${s.sourceCharPosition}: ${Math.round(s.duration)} ms (layout ${Math.round(s.forcedStyleAndLayoutDuration)})`),
        };
      }
    }).observe({ type: "long-animation-frame", buffered: false });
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

  // The page's subscriptions (sub → stream), and when each log line came.
  const subs = new Map<string, string>();
  const logFrames: number[] = [];
  page.on("websocket", (ws) => {
    ws.on("framesent", (f) => {
      const m = JSON.parse(String(f.payload)) as { type: string; sub: string; stream: string };
      if (m.type === "subscribe") subs.set(m.sub, m.stream);
      if (m.type === "unsubscribe") subs.delete(m.sub);
    });
    ws.on("framereceived", (f) => {
      const m = JSON.parse(String(f.payload)) as { stream?: string };
      if (m.stream === "logs") logFrames.push(Date.now());
    });
  });
  const openStreams = () => [...subs.values()].sort();

  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Performance.enable");
  /** The JS heap in bytes, after a forced garbage collection. */
  const heap = async () => {
    await cdp.send("HeapProfiler.collectGarbage");
    await cdp.send("HeapProfiler.collectGarbage");
    return (await cdp.send("Runtime.getHeapUsage")).usedSize;
  };
  /** The heap, and the page's event listeners and DOM nodes, after a forced garbage collection. */
  const memory = async () => {
    const used = await heap();
    const m = Object.fromEntries((await cdp.send("Performance.getMetrics")).metrics.map((x) => [x.name, x.value]));
    return { heap: used, listeners: m.JSEventListeners, nodes: m.Nodes };
  };
  /** Event listeners on the hidden dashboard and everything in it. */
  const hiddenListeners = async () => {
    const { result } = await cdp.send("Runtime.evaluate", { expression: `document.querySelector('ol[aria-label="Log lines"]').closest("main")` });
    const { listeners } = await cdp.send("DOMDebugger.getEventListeners", { objectId: result.objectId!, depth: -1, pierce: true });
    await cdp.send("Runtime.releaseObject", { objectId: result.objectId! });
    return listeners.length;
  };
  /**
   * Leaves the dashboard in-app for the not-found page and, once it has
   * settled, returns its memory, its open streams and how many log lines
   * came in the 5 s after that.
   */
  const leave = async () => {
    await page.getByRole("button", { name: "Search drones…" }).click();
    const search = page.getByRole("combobox", { name: "Search drones" });
    await search.fill("no-such-drone"); // a well-formed ID no drone has: "Open" takes it to the not-found page
    await search.press("Enter");
    await expect(page).toHaveURL(new RegExp(`${awayPage}$`));
    await expect(page.getByRole("heading", { name: "Drone not found" })).toBeVisible({ timeout: 15_000 });
    await page.waitForTimeout(3_000);
    const settled = Date.now();
    await page.waitForTimeout(5_000);
    const m = await memory();
    return { ...m, inside: await hiddenListeners(), streams: openStreams(), logLines: logFrames.filter((t) => t > settled).length };
  };
  /** Back to the dashboard in-app, the one left hidden. */
  const back = async () => {
    await page.getByRole("link", { name: "Back to the fleet" }).click();
    await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({ timeout: 30_000 });
  };

  await page.goto("/");
  await expect(page.getByRole("status", { name: "Connection" })).toContainText("Live", { timeout: 15_000 });
  await page.getByRole("button", { name: "Open logs" }).click(); // the docked logs start closed; the choice holds for the rest of the drill
  await expect(page.getByRole("list", { name: "Log lines" }).getByRole("listitem").first()).toBeVisible({ timeout: 30_000 });
  /** Storms every storm drone; a refused burst fails the drill. */
  const storm = async () => {
    const answers = await Promise.all(stormDrones.map((d) => request.post(`${control}/control/drones/${d}/burst`)));
    answers.forEach((res, i) => expect(res.ok(), `burst of ${stormDrones[i]}: HTTP ${res.status()}`).toBe(true));
  };

  // Warm up: storm already, and let the ring fill before taking the baseline.
  for (let s = 0; s < warmupSeconds; s += 10) {
    await storm();
    await page.waitForTimeout(10_000);
  }
  // The baseline, then back to the dashboard for the storm.
  const before = await leave();
  await back();
  await storm();
  // Back, the view reloads: its rate line shows after a few seconds of skipping.
  await expect(page.getByText(/^Live rate ~/)).toBeVisible({ timeout: 15_000 });
  const start = await heap();
  await recording(true);

  const end = Date.now() + stormSeconds * 1000;
  const rowSamples: number[] = [];
  /** Whether the rate line showed, at each check. */
  const rateSamples: boolean[] = [];
  while (Date.now() < end) {
    await storm();
    rowSamples.push(await page.getByRole("list", { name: "Log lines" }).getByRole("listitem").count());
    rateSamples.push(await page.getByText(/^Live rate ~[\d,]+ lines\/s, showing [\d,]+\/s; narrow the filter to see every line$/).isVisible());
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

  // After the storm, the fleet's usual flood goes on: a post-GC sample a
  // minute apart. The first is the plateau.
  const quiet = [await memory()];
  for (let i = 1; i < quietSamples; i++) {
    await page.waitForTimeout(60_000);
    quiet.push(await memory());
  }
  const mean = (k: "heap" | "listeners" | "nodes") => (quiet[0][k] + quiet[1][k]) / 2;
  const plateau = { heap: mean("heap"), listeners: mean("listeners"), nodes: mean("nodes") };
  const finish = quiet.at(-1)!;
  const minutes = quiet.map((_, i) => i);
  const trend = {
    heap: slope(minutes, quiet.map((q) => q.heap)),
    listeners: slope(minutes, quiet.map((q) => q.listeners)),
    nodes: slope(minutes, quiet.map((q) => q.nodes)),
  };
  const p = await probe();

  // Leave the log view again, for the page the baseline was taken on.
  const after = await leave();
  const logLists = await page.locator('ol[aria-label="Log lines"]').count();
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
    heapAfterStormMB: quiet.map((q) => +(q.heap / 2 ** 20).toFixed(2)),
    heapRiseMB: +((finish.heap - plateau.heap) / 2 ** 20).toFixed(2),
    heapSlopeKBPerMin: +(trend.heap / 2 ** 10).toFixed(1),
    listenersAfterStorm: quiet.map((q) => q.listeners),
    listenersSlopePerMin: +trend.listeners.toFixed(1),
    nodesAfterStorm: quiet.map((q) => q.nodes),
    nodesSlopePerMin: +trend.nodes.toFixed(1),
    awayBefore: { heapMB: +(before.heap / 2 ** 20).toFixed(2), listenersOutside: before.listeners - before.inside, listenersHidden: before.inside, nodes: before.nodes, streams: before.streams, logLines: before.logLines },
    awayAfter: { heapMB: +(after.heap / 2 ** 20).toFixed(2), listenersOutside: after.listeners - after.inside, listenersHidden: after.inside, nodes: after.nodes, streams: after.streams, logLines: after.logLines },
    frames: p.frames,
    framesWithin17ms: +((100 * p.bins.slice(0, 17).reduce((a, b) => a + b, 0)) / p.frames).toFixed(2),
    framesWithin25ms: +((100 * p.bins.slice(0, 25).reduce((a, b) => a + b, 0)) / p.frames).toFixed(2),
    frameP95ms: pct(0.95),
    frameMaxMs: +p.maxGapMs.toFixed(1),
    longTasks: p.longTasks,
    longestTaskMs: Math.round(p.longestTaskMs),
    longestFrame: p.longestFrame,
    maxRows: p.maxRows,
    rowSamples: `${Math.min(...rowSamples)}–${Math.max(...rowSamples)}`,
    dividersPerSecond: +(p.dividers / stormSeconds).toFixed(2),
    rateLineShown: `${rateSamples.filter(Boolean).length}/${rateSamples.length}`,
    pauseMs,
  };
  console.log("log storm:", JSON.stringify(result));
  await testInfo.attach("log storm numbers", { body: JSON.stringify(result, null, 2), contentType: "application/json" });

  // Skipping is continuous all storm long: the rate line, not dividers.
  expect(rateSamples.every(Boolean), `rate line shown at ${result.rateLineShown} checks`).toBe(true);
  expect(p.maxRows, "most rows in the DOM").toBeLessThanOrEqual(maxRows);
  expect(finish.heap - plateau.heap, `heap after the storm: ${result.heapAfterStormMB.join(", ")} MB`).toBeLessThanOrEqual(maxRiseBytes);
  expect(finish.listeners, `event listeners after the storm: ${result.listenersAfterStorm.join(", ")}`).toBeLessThanOrEqual(plateau.listeners * maxCountRise);
  expect(finish.nodes, `DOM nodes after the storm: ${result.nodesAfterStorm.join(", ")}`).toBeLessThanOrEqual(plateau.nodes * maxCountRise);
  if (quiet.length > 3) {
    expect(trend.heap, `heap trend after the storm (${result.heapSlopeKBPerMin} KB/min)`).toBeLessThan(maxSlope.heap);
    expect(trend.listeners, "event-listener trend after the storm (per minute)").toBeLessThan(maxSlope.listeners);
    expect(trend.nodes, "DOM-node trend after the storm (per minute)").toBeLessThan(maxSlope.nodes);
  }
  // Away from the log view, the storm left nothing behind: the one hidden
  // dashboard, as at the baseline, and no subscription of its own.
  expect(logLists, "log views in the page (the hidden dashboard)").toBe(1);
  expect(after.streams, "open subscriptions on the not-found page").toEqual(before.streams);
  expect(after.logLines, "log lines arriving on the not-found page").toBe(0);
  expect(after.listeners - after.inside, "event listeners outside the hidden dashboard, after against before").toBe(before.listeners - before.inside);
  expect(Math.abs(after.inside - before.inside), `the hidden dashboard's event listeners: ${before.inside} → ${after.inside}`).toBeLessThanOrEqual(before.inside * maxAwayChange.hiddenListeners);
  expect(Math.abs(after.nodes - before.nodes), `DOM nodes on the not-found page: ${before.nodes} → ${after.nodes}`).toBeLessThanOrEqual(before.nodes * maxAwayChange.nodes);
  expect(Math.abs(after.heap - before.heap), `heap on the not-found page: ${result.awayBefore.heapMB} → ${result.awayAfter.heapMB} MB`).toBeLessThanOrEqual(maxAwayHeapBytes);
  // The frame budget (web dashboard design, "Testing"): no main-thread task
  // of 50 ms or more, and 95% of frames within 25 ms of the one before (60 Hz
  // is 16.7 ms; the slack keeps a busy CI machine from failing the drill).
  expect(p.longTasks, `long tasks (longest ${result.longestTaskMs} ms)`).toBe(0);
  expect(result.frameP95ms, "95th percentile time between frames (ms)").toBeLessThanOrEqual(25);
});
