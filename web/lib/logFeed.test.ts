import { describe, expect, test } from "vitest";

import { LOG_BUFFER_LINES } from "./config";
import type { LogLine } from "./live";
import { type LogItem, LogFeed, isSkipped } from "./logFeed";

let seq = 0;
function line(message: string, extra: Partial<LogLine> = {}): LogLine {
  seq++;
  return { drone_id: "drn-0001", boot_id: "b1", seq, source: "kernel", level: "INFO", timestamp: "2026-12-09T10:00:00Z", error_code: 0, flow_id: 0, message, ...extra };
}

const shown = (f: LogFeed) => f.lines.toArray().map((i: LogItem) => (isSkipped(i) ? `[${i.skipped} skipped]` : i.message));

/** A feed past its first backfill, showing live lines. */
function live(capacity = 10): LogFeed {
  const f = new LogFeed(capacity);
  f.backfilled(f.reset(), []);
  return f;
}

describe("LogFeed", () => {
  test("holds NEXT_PUBLIC_LOG_BUFFER_LINES by default and starts live", () => {
    const f = new LogFeed();
    expect(f.capacity).toBe(LOG_BUFFER_LINES);
    expect([f.paused, f.loading, f.backfillFailed, f.newWhilePaused, f.generation]).toEqual([false, false, false, 0, 0]);
    f.line(line("a"));
    expect(shown(f)).toEqual(["a"]);
  });

  test("gives every item its own ID, so a line delivered twice shows twice", () => {
    const f = live();
    const l = line("again");
    f.line(l);
    f.line(l);
    f.skipped(3);
    const ids = f.lines.toArray().map((i) => i.id);
    expect(new Set(ids).size).toBe(3);
    expect(shown(f)).toEqual(["again", "again", "[3 skipped]"]);
  });

  test("bumps its version on every change", () => {
    const f = live();
    const seen = new Set([f.version]);
    for (const change of [() => f.line(line("x")), () => f.skipped(1), () => f.pause(), () => f.line(line("y")), () => f.resume(), () => f.reset()]) {
      change();
      expect(seen.has(f.version)).toBe(false);
      seen.add(f.version);
    }
  });

  test("IDs in the view grow from oldest to newest, through backfills and resumes", () => {
    const f = new LogFeed(20);
    let gen = f.reset();
    f.line(line("waited"));
    f.backfilled(gen, [line("s2"), line("s1")]);
    f.pause();
    for (let i = 0; i < 25; i++) f.line(line(`p${i}`));
    f.resume();
    gen = f.reset();
    f.line(line("waited again"));
    f.backfillError(gen);
    f.line(line("last"));
    const ids = f.lines.toArray().map((i) => i.id);
    expect(ids).toEqual([...ids].sort((a, b) => a - b));
    expect(new Set(ids).size).toBe(ids.length);
  });

  test("a live line that only shares drone, boot and seq with a stored one is kept (clock-skew logs repeat a seq)", () => {
    const f = new LogFeed(10);
    const gen = f.reset();
    const stored = line("skew 1", { seq: -2, timestamp: "2026-12-09T09:00:00Z" });
    f.line({ ...stored, message: "skew 2", timestamp: "2026-12-09T10:00:00Z" });
    f.backfilled(gen, [stored]);
    expect(shown(f)).toEqual(["skew 1", "skew 2"]);
  });

  test("markers with no line between them make one divider, live, paused and loading", () => {
    const f = live();
    f.line(line("a"));
    f.skipped(3);
    f.skipped(4);
    f.line(line("b"));
    f.skipped(1);
    expect(shown(f)).toEqual(["a", "[7 skipped]", "b", "[1 skipped]"]);
    f.skipped(2); // onto the newest divider in the view
    expect(shown(f)).toEqual(["a", "[7 skipped]", "b", "[3 skipped]"]);

    f.pause();
    f.skipped(5);
    f.skipped(5);
    f.line(line("c"));
    f.resume();
    expect(shown(f)).toEqual(["a", "[7 skipped]", "b", "[13 skipped]", "c"]); // merged on resume too

    const gen = f.reset();
    f.skipped(1);
    f.skipped(1);
    f.backfilled(gen, [line("stored")]);
    expect(shown(f)).toEqual(["stored", "[2 skipped]"]);
  });

  describe("pause", () => {
    test("freezes the view, counts new lines exactly, and resume appends them", () => {
      const f = live();
      f.line(line("before"));
      f.pause();
      f.pause(); // twice is once
      expect(f.paused).toBe(true);
      f.line(line("p1"));
      f.skipped(4); // a divider, not a line
      f.line(line("p2"));
      expect(shown(f)).toEqual(["before"]);
      expect(f.newWhilePaused).toBe(2);
      f.resume();
      f.resume(); // twice is once
      expect(f.paused).toBe(false);
      expect(f.newWhilePaused).toBe(0);
      expect(shown(f)).toEqual(["before", "p1", "[4 skipped]", "p2"]);
    });

    test("counts past the second ring's size, and shows what it dropped as one divider", () => {
      const f = live(3);
      f.pause();
      for (let i = 0; i < 7; i++) f.line(line(`p${i}`));
      expect(f.newWhilePaused).toBe(7);
      f.resume();
      // The ring kept p4..p6; the divider takes p4's place: 5 lines not shown.
      expect(shown(f)).toEqual(["[5 skipped]", "p5", "p6"]);
    });

    test("a server divider the dropped lines leave oldest is counted into the new one", () => {
      const f = live(3);
      f.pause();
      f.line(line("p0"));
      f.skipped(10);
      f.line(line("p1"));
      f.line(line("p2")); // pushes p0 out: the ring holds [10 skipped], p1, p2
      f.resume();
      expect(shown(f)).toEqual(["[11 skipped]", "p1", "p2"]);
    });
  });

  describe("reset and backfill", () => {
    test("reset empties every ring, resumes and waits for its backfill", () => {
      const f = live();
      f.line(line("old"));
      f.pause();
      f.line(line("held"));
      const gen = f.reset();
      expect(gen).toBe(f.generation);
      expect([f.lines.size, f.paused, f.loading, f.newWhilePaused]).toEqual([0, false, true, 0]);
      f.backfilled(gen, []);
      expect(shown(f)).toEqual([]);
    });

    test("backfilled lines come oldest first, then live lines that waited, without the ones both had", () => {
      const f = new LogFeed(10);
      const gen = f.reset();
      const stored = [line("s1"), line("s2"), line("s3")];
      f.line(stored[2]); // live, and also in the backfill
      f.skipped(5);
      f.line(line("live"));
      expect(shown(f)).toEqual([]); // waiting
      f.backfilled(gen, [...stored].reverse()); // the API answers newest first
      expect(f.loading).toBe(false);
      expect(shown(f)).toEqual(["s1", "s2", "s3", "[5 skipped]", "live"]);
    });

    test("a stale backfill, or one when not loading, is ignored", () => {
      const f = new LogFeed(10);
      const first = f.reset();
      const second = f.reset();
      f.backfilled(first, [line("stale")]);
      f.backfillError(first);
      expect(f.loading).toBe(true);
      f.backfilled(second, [line("fresh")]);
      f.backfilled(second, [line("again")]);
      f.backfillError(second);
      expect(shown(f)).toEqual(["fresh"]);
      expect(f.backfillFailed).toBe(false);
    });

    test("a failed backfill shows the live lines that waited, and says so", () => {
      const f = new LogFeed(10);
      const gen = f.reset();
      f.line(line("live"));
      f.backfillError(gen);
      expect([f.loading, f.backfillFailed]).toEqual([false, true]);
      expect(shown(f)).toEqual(["live"]);
      f.backfilled(f.reset(), []);
      expect(f.backfillFailed).toBe(false);
    });

    test("paused while loading, the lines that waited go aside too", () => {
      const f = new LogFeed(10);
      const gen = f.reset();
      f.line(line("waited"));
      f.pause();
      f.backfilled(gen, [line("stored")]);
      expect(shown(f)).toEqual(["stored"]);
      expect(f.newWhilePaused).toBe(1);
      f.resume();
      expect(shown(f)).toEqual(["stored", "waited"]);
    });
  });
});
