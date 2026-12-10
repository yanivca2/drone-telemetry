import { describe, expect, test } from "vitest";

import type { TelemetryHistory } from "./api";
import { addFrames, gapAfter, isLiveRange, type LiveFrame, mergeSeries } from "./history";
import type { TelemetryFrame } from "./live";

const at = (hms: string) => Date.parse(`2026-12-09T${hms}Z`);

function history(points: [string, number, number][], bucketMs = 10_000): TelemetryHistory {
  return {
    drone_id: "drn-0001", metric: "battery_pct", source: "raw", from: "2026-12-09T10:00:00Z", to: "2026-12-09T10:15:00Z", bucket_ms: bucketMs,
    points: points.map(([t, avg, samples]) => ({ t: `2026-12-09T${t}Z`, avg, min: avg, samples })),
  };
}

function frame(seq: number, hms: string, battery: number, over: Partial<TelemetryFrame> = {}): TelemetryFrame {
  return {
    drone_id: "drn-0001", boot_id: "b1", seq, timestamp: `2026-12-09T${hms}Z`, location: { lat: 52, lon: 5 },
    battery_pct: battery, signal_dbm: -60, motor_temp_c: 40, status: "FLYING", class: "current", ...over,
  };
}

/** Frames that arrived at client time 1000, after a history fetched at 500. */
const arrived = (...frames: TelemetryFrame[]): LiveFrame[] => frames.map((frame) => ({ frame, at: 1000 }));

describe("mergeSeries", () => {
  test("a late frame lands in its own bucket, not at the end", () => {
    const live = arrived(frame(10, "10:14:00", 40), frame(12, "10:14:20", 60), frame(11, "10:14:10", 50, { class: "history" }));
    expect(mergeSeries(undefined, 0, live, "battery_pct", at("10:00:00"))).toEqual([
      { t: at("10:14:00"), value: 40, min: 40, max: 40, band: [40, 40] },
      { t: at("10:14:10"), value: 50, min: 50, max: 50, band: [50, 50] },
      { t: at("10:14:20"), value: 60, min: 60, max: 60, band: [60, 60] },
    ]);
  });

  test("frames are averaged per bucket: the chart never draws more points than buckets", () => {
    const live = arrived(frame(1, "10:14:01", 40), frame(2, "10:14:02", 42), frame(3, "10:14:09.999", 44), frame(4, "10:14:10", 50));
    expect(mergeSeries(undefined, 0, live, "battery_pct", at("10:00:00"))).toEqual([
      { t: at("10:14:00"), value: 42, min: 40, max: 44, band: [40, 44] },
      { t: at("10:14:10"), value: 50, min: 50, max: 50, band: [50, 50] },
    ]);
  });

  test("frames that arrived after the history fold into its buckets, weighted by its samples", () => {
    const h = history([["10:01:00", 80, 9], ["10:01:10", 70, 4]]);
    const live: LiveFrame[] = [
      { frame: frame(1, "10:01:05", 0), at: 400 }, // arrived before the history was read: in it already
      { frame: frame(2, "10:01:09", 90), at: 600 }, // the edge bucket's last frame
      { frame: frame(3, "10:01:15", 20), at: 700 }, // late, into a bucket the history holds
      { frame: frame(4, "10:01:25", 10), at: 800 }, // a new bucket
    ];
    expect(mergeSeries(h, 500, live, "battery_pct", at("10:00:00"))).toEqual([
      // The history knows only these buckets' minimum: no band.
      { t: at("10:01:00"), value: (80 * 9 + 90) / 10, min: 80, max: null, band: null },
      { t: at("10:01:10"), value: (70 * 4 + 20) / 5, min: 20, max: null, band: null },
      { t: at("10:01:20"), value: 10, min: 10, max: 10, band: [10, 10] },
    ]);
  });

  test("each bucket's band runs from its minimum to its maximum, widened by later frames", () => {
    const h: TelemetryHistory = {
      ...history([]),
      points: [
        { t: "2026-12-09T10:01:00Z", avg: 50, min: 45, max: 95, samples: 6 },
        { t: "2026-12-09T10:01:10Z", avg: 50, min: 48, max: 52, samples: 6 },
      ],
    };
    const live: LiveFrame[] = [
      { frame: frame(1, "10:01:12", 20), at: 600 },
      { frame: frame(2, "10:01:13", 60), at: 600 },
    ];
    expect(mergeSeries(h, 500, live, "battery_pct", at("10:00:00")).map((p) => p.band)).toEqual([
      [45, 95],
      [20, 60],
    ]);
  });

  test("buckets further apart than gapAfter are split by a null", () => {
    const h = history([["10:01:00", 80, 1], ["10:01:10", 79, 1], ["10:05:00", 70, 1]]);
    expect(mergeSeries(h, 0, [], "battery_pct", at("10:00:00"))).toEqual([
      { t: at("10:01:00"), value: 80, min: 80, max: null, band: null },
      { t: at("10:01:10"), value: 79, min: 79, max: null, band: null },
      { t: (at("10:01:10") + at("10:05:00")) / 2, value: null, min: null, max: null, band: null },
      { t: at("10:05:00"), value: 70, min: 70, max: null, band: null },
    ]);
    // A longer minimum gap joins them.
    expect(mergeSeries(h, 0, [], "battery_pct", at("10:00:00"), 300_000).every((p) => p.value !== null)).toBe(true);
  });

  test("a bucket that started before the range still shows if it ends inside it", () => {
    const h = history([["09:58:00", 1, 1], ["09:59:00", 2, 1]], 60_000);
    expect(mergeSeries(h, 0, [], "battery_pct", at("09:59:30")).map((p) => p.value)).toEqual([2]);
  });

  test("the metric picks the frame's field", () => {
    expect(mergeSeries(undefined, 0, arrived(frame(1, "10:14:00", 40)), "motor_temp_c", at("10:00:00"))[0].value).toBe(40);
    expect(mergeSeries(undefined, 0, arrived(frame(1, "10:14:00", 40)), "signal_dbm", at("10:00:00"))[0].value).toBe(-60);
  });
});

describe("addFrames", () => {
  test("a frame counts once by (boot, seq)", () => {
    const one = addFrames(new Map(), arrived(frame(1, "10:14:00", 40), frame(1, "10:14:00", 41), frame(1, "10:14:00", 42, { boot_id: "b2" })));
    expect([...one.values()].map((f) => f.frame.battery_pct)).toEqual([40, 42]);
    expect(addFrames(one, arrived(frame(1, "10:14:00", 43))).size).toBe(2);
  });

  test("keeps the newest frames to arrive, up to the cap", () => {
    const kept = addFrames(new Map(), arrived(frame(1, "10:14:03", 1), frame(2, "10:14:01", 2), frame(3, "10:14:02", 3)), 2);
    expect([...kept.values()].map((f) => f.frame.seq)).toEqual([2, 3]);
  });
});

test("gaps scale with the bucket, never under the minimum", () => {
  expect(gapAfter(10_000)).toBe(30_000);
  expect(gapAfter(60_000)).toBe(180_000);
  expect(gapAfter(10_000, 45_000)).toBe(45_000);
});

test("only the short ranges take live frames", () => {
  expect(["15m", "1h", "6h", "24h"].map((r) => isLiveRange(r as "15m"))).toEqual([true, true, false, false]);
});
