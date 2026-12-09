import { describe, expect, test } from "vitest";

import { LOG_BUFFER_LINES } from "./config";
import { LogBuffer } from "./logBuffer";

describe("LogBuffer", () => {
  test("holds NEXT_PUBLIC_LOG_BUFFER_LINES lines by default", () => {
    expect(new LogBuffer().capacity).toBe(LOG_BUFFER_LINES);
  });

  test("refuses a capacity that is not a positive integer", () => {
    for (const bad of [0, -1, 1.5, Number.NaN]) expect(() => new LogBuffer(bad)).toThrow(RangeError);
  });

  test("keeps items oldest first until full", () => {
    const b = new LogBuffer<number>(3);
    expect(b.size).toBe(0);
    expect(b.toArray()).toEqual([]);
    b.push(1);
    b.push(2);
    expect(b.size).toBe(2);
    expect(b.toArray()).toEqual([1, 2]);
    expect(b.at(0)).toBe(1);
    expect(b.at(1)).toBe(2);
  });

  test("overwrites the oldest once full, so its size never exceeds capacity", () => {
    const b = new LogBuffer<number>(3);
    for (let i = 1; i <= 10; i++) {
      b.push(i);
      expect(b.size).toBeLessThanOrEqual(3);
    }
    expect(b.toArray()).toEqual([8, 9, 10]);
    expect(b.evicted).toBe(7);
    expect([b.at(0), b.at(1), b.at(2)]).toEqual([8, 9, 10]);
  });

  test("reads and replaces its newest item", () => {
    const b = new LogBuffer<number>(2);
    expect(b.newest()).toBeUndefined();
    b.replaceNewest(9); // empty: nothing to replace
    expect(b.size).toBe(0);
    for (const n of [1, 2, 3]) b.push(n);
    expect(b.newest()).toBe(3);
    const v = b.version;
    b.replaceNewest(30);
    expect(b.toArray()).toEqual([2, 30]);
    expect(b.version).not.toBe(v);
  });

  test("returns undefined outside 0..size-1", () => {
    const b = new LogBuffer<string>(4);
    b.push("a");
    for (const i of [-1, 1, 4, 0.5]) expect(b.at(i)).toBeUndefined();
  });

  test("bumps its version on every change", () => {
    const b = new LogBuffer<number>(2);
    const v0 = b.version;
    b.push(1);
    const v1 = b.version;
    expect(v1).not.toBe(v0);
    b.push(2);
    b.push(3); // overwrite
    expect(b.version).not.toBe(v1);
    const v3 = b.version;
    b.clear();
    expect(b.version).not.toBe(v3);
  });

  test("clear empties it and it fills again from the start", () => {
    const b = new LogBuffer<number>(3);
    for (let i = 0; i < 5; i++) b.push(i);
    b.clear();
    expect(b.evicted).toBe(2); // clear evicts nothing
    expect(b.size).toBe(0);
    expect(b.at(0)).toBeUndefined();
    b.push(42);
    expect(b.toArray()).toEqual([42]);
  });

  test("matches a plain array's last-n window for any sequence of pushes and clears", () => {
    // A small deterministic fuzz: a model array against the ring.
    let seed = 7;
    const rand = () => (seed = (seed * 1103515245 + 12345) % 2 ** 31) / 2 ** 31;
    for (let round = 0; round < 50; round++) {
      const cap = 1 + Math.floor(rand() * 8);
      const b = new LogBuffer<number>(cap);
      let model: number[] = [];
      for (let step = 0; step < 200; step++) {
        if (rand() < 0.03) {
          b.clear();
          model = [];
        } else {
          b.push(step);
          model = [...model, step].slice(-cap);
        }
        expect(b.toArray()).toEqual(model);
        expect(b.size).toBe(model.length);
      }
    }
  });
});
