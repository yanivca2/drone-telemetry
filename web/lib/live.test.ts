import { describe, expect, test } from "vitest";

import { parseLiveEvent } from "./live";

describe("parseLiveEvent", () => {
  test("accepts log and telemetry events", () => {
    const log = { type: "event", stream: "logs", seq: 1, data: { message: "hi" } };
    expect(parseLiveEvent(JSON.stringify(log))).toEqual(log);
    const frame = { type: "event", stream: "telemetry", seq: 2, data: { battery_pct: 50 } };
    expect(parseLiveEvent(JSON.stringify(frame))).toEqual(frame);
  });

  test.each([
    ["not a string", 42],
    ["not JSON", "{"],
    ["not an object", "7"],
    ["null", "null"],
    ["another type", JSON.stringify({ type: "resync", stream: "logs", seq: 1, data: {} })],
    ["an unknown stream", JSON.stringify({ type: "event", stream: "alerts", seq: 1, data: {} })],
    ["no seq", JSON.stringify({ type: "event", stream: "logs", data: {} })],
    ["no data", JSON.stringify({ type: "event", stream: "logs", seq: 1 })],
    ["null data", JSON.stringify({ type: "event", stream: "logs", seq: 1, data: null })],
  ])("rejects %s", (_, raw) => {
    expect(parseLiveEvent(raw)).toBeNull();
  });
});
