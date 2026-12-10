"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";

import { type Metric, type TelemetryHistory, api } from "./api";
import { CHART_GAP_MIN_MS, CHART_LIVE_FRAMES, CHART_RELOAD_MS } from "./config";
import type { TelemetryFrame } from "./live";
import { useLiveStream } from "./liveSocket";
import { nextFrame } from "./useFleet";

/** The chart's ranges (web dashboard design, "View 2: Drone Inspector"). */
export const chartRanges = ["15m", "1h", "6h", "24h"] as const;
export type ChartRange = (typeof chartRanges)[number];

const minute = 60_000;
export const rangeMs: Record<ChartRange, number> = { "15m": 15 * minute, "1h": 60 * minute, "6h": 360 * minute, "24h": 1440 * minute };

/** Ranges that take live frames; longer ones reload their history every CHART_RELOAD_MS instead. */
export const isLiveRange = (r: ChartRange) => r === "15m" || r === "1h";

/**
 * One point of the line: a bucket's start and average, null to break the
 * line; the bucket's minimum and maximum, each null where unknown (rollup
 * minutes stored before the rollup kept both) or at a break; and the band
 * between them, null unless both are known.
 */
export type ChartPoint = { t: number; value: number | null; min: number | null; max: number | null; band: [number, number] | null };

/** A live frame and the client time it arrived. */
export type LiveFrame = { frame: TelemetryFrame; at: number };

/** The bucket size before the history says (the server's default for short ranges). */
const defaultBucketMs = 10_000;

/** The server's bucket origin (internal/store bucketOrigin): bucket starts are multiples of the size from it. */
const bucketOrigin = Date.UTC(2000, 0, 1);

const bucketOf = (t: number, bucketMs: number) => bucketOrigin + Math.floor((t - bucketOrigin) / bucketMs) * bucketMs;

/**
 * Two neighbouring buckets further apart than this are not joined: the
 * drone was silent (offline) between them, and the chart shows a gap.
 */
export function gapAfter(bucketMs: number, minGapMs: number = CHART_GAP_MIN_MS): number {
  return Math.max(3 * bucketMs, minGapMs);
}

/**
 * The line to draw, one point per bucket of the history's size, oldest
 * first, from `from` on: the history's averages, with live frames folded in
 * by their own timestamps, so a late frame updates its bucket rather than
 * going to the end. Only frames that arrived after the history was read
 * (fetchedAt, client time) are added, as the history counts the earlier
 * ones; each bucket's average weighs the history's samples and the frames
 * alike, and widen its minimum and maximum. The line keeps the history's at
 * most 500 points, plus the live edge. A null point breaks it wherever two
 * buckets are further apart than gapAfter.
 */
export function mergeSeries(
  history: TelemetryHistory | undefined,
  fetchedAt: number,
  live: Iterable<LiveFrame>,
  metric: Metric,
  from: number,
  minGapMs: number = CHART_GAP_MIN_MS,
): ChartPoint[] {
  const bucketMs = history?.bucket_ms ?? defaultBucketMs;
  // lo and hi are undefined while unknown, and later frames leave them so:
  // a bound from those frames alone could be too narrow.
  const buckets = new Map<number, { sum: number; n: number; lo?: number; hi?: number }>();
  for (const p of history?.points ?? []) buckets.set(Date.parse(p.t), { sum: p.avg * p.samples, n: p.samples, lo: p.min, hi: p.max });
  for (const { frame, at } of live) {
    if (history && at <= fetchedAt) continue;
    const b = bucketOf(Date.parse(frame.timestamp), bucketMs);
    const v = frame[metric];
    const have = buckets.get(b);
    buckets.set(
      b,
      have
        ? { sum: have.sum + v, n: have.n + 1, lo: have.lo === undefined ? undefined : Math.min(have.lo, v), hi: have.hi === undefined ? undefined : Math.max(have.hi, v) }
        : { sum: v, n: 1, lo: v, hi: v },
    );
  }
  const starts = [...buckets.keys()].filter((t) => t + bucketMs > from).sort((a, b) => a - b);
  const gap = gapAfter(bucketMs, minGapMs);
  const out: ChartPoint[] = [];
  for (const t of starts) {
    const prev = out.at(-1);
    if (prev && t - prev.t > gap) out.push({ t: (prev.t + t) / 2, value: null, min: null, max: null, band: null });
    const { sum, n, lo, hi } = buckets.get(t)!;
    const known = lo !== undefined && hi !== undefined;
    out.push({ t, value: sum / n, min: lo ?? null, max: hi ?? null, band: known ? [lo, hi] : null });
  }
  return out;
}

/**
 * frames with incoming added, keyed by (boot_id, seq) so a repeat counts
 * once, keeping the newest `cap` to arrive. Returns a new map.
 */
export function addFrames(
  frames: ReadonlyMap<string, LiveFrame>,
  incoming: LiveFrame[],
  cap: number = CHART_LIVE_FRAMES,
): Map<string, LiveFrame> {
  const next = new Map(frames);
  for (const f of incoming) {
    const key = `${f.frame.boot_id}/${f.frame.seq}`;
    if (!next.has(key)) next.set(key, f);
  }
  for (const key of next.keys()) {
    if (next.size <= cap) break;
    next.delete(key);
  }
  return next;
}

/** Query keys of the chart's history. */
export const historyKeys = {
  all: (droneId: string) => ["history", droneId] as const,
  one: (droneId: string, metric: Metric, range: ChartRange) => ["history", droneId, metric, range] as const,
};

const noFrames: ReadonlyMap<string, LiveFrame> = new Map();

/**
 * A drone's chart data: its history for metric over range from REST,
 * reloaded whenever the chart shows it again, and, for the 15 min and 1 h
 * ranges, every live frame the telemetry stream carries (current, stale and
 * history alike), taken in once per animation frame. Longer ranges take no
 * frames and reload every CHART_RELOAD_MS. A skip, resync or reconnect
 * reloads the history, which holds whatever the stream lost.
 */
export function useTelemetryHistory(droneId: string, metric: Metric, range: ChartRange) {
  const qc = useQueryClient();
  const live = isLiveRange(range);
  const history = useQuery({
    queryKey: historyKeys.one(droneId, metric, range),
    queryFn: ({ signal }) => {
      const to = Date.now();
      return api.telemetryHistory(droneId, { metric, from: new Date(to - rangeMs[range]).toISOString(), to: new Date(to).toISOString() }, signal);
    },
    // The app's queries stay fresh by default; a history is a snapshot of
    // its moment, so showing it again reloads it.
    staleTime: 0,
    refetchInterval: live ? false : CHART_RELOAD_MS,
  });

  const [frames, setFrames] = useState(noFrames);
  const pending = useRef<LiveFrame[]>([]);
  const scheduled = useRef(false);
  const liveRef = useRef(live);
  useEffect(() => {
    liveRef.current = live;
  }, [live]);
  const reload = () => void qc.invalidateQueries({ queryKey: historyKeys.all(droneId) });
  useLiveStream(
    "telemetry",
    { drone_id: droneId },
    {
      onEvent: (raw) => {
        const frame = raw as TelemetryFrame;
        if (frame.drone_id !== droneId || !liveRef.current) return;
        pending.current.push({ frame, at: Date.now() });
        if (scheduled.current) return;
        scheduled.current = true;
        nextFrame(() => {
          scheduled.current = false;
          const incoming = pending.current;
          pending.current = [];
          setFrames((old) => addFrames(old, incoming));
        });
      },
      onSkipped: reload,
      onResync: reload,
    },
  );
  return {
    history: history.data,
    /** Client time the history arrived: frames from before it are in it. */
    fetchedAt: history.dataUpdatedAt,
    /** Live frames by (boot_id, seq); empty for ranges that take none. */
    live: live ? frames : noFrames,
    error: history.error,
    loading: history.isPending,
    refetch: history.refetch,
  };
}
