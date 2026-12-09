import { describe, expect, test } from "vitest";

import { type LogFilters, parseLogFilters, serverFilter, writeLogFilters } from "./logFilters";

const all: LogFilters = { level: "all", source: "all", device: "" };

describe("log filters in the URL", () => {
  test("default to everything", () => {
    expect(parseLogFilters(new URLSearchParams())).toEqual(all);
  });

  test("read what they know and ignore the rest", () => {
    expect(parseLogFilters(new URLSearchParams("severity=warn&source=kernel&device=drn-0042"))).toEqual({ level: "warn", source: "kernel", device: "drn-0042" });
    expect(parseLogFilters(new URLSearchParams("severity=loud&source=server"))).toEqual(all);
  });

  test("write round-trips, leaving defaults out and other params alone", () => {
    const f: LogFilters = { level: "critical", source: "agent", device: "drn" };
    const written = writeLogFilters(new URLSearchParams("status=online"), f);
    expect(written.toString()).toBe("status=online&severity=critical&source=agent&device=drn");
    expect(parseLogFilters(written)).toEqual(f);
    expect(writeLogFilters(written, all).toString()).toBe("status=online");
  });
});

describe("serverFilter", () => {
  test("All sends no filter", () => {
    expect(serverFilter(all, undefined)).toEqual({});
  });

  test.each([
    ["info", ["INFO", "WARN", "ERROR", "CRITICAL"]],
    ["warn", ["WARN", "ERROR", "CRITICAL"]],
    ["critical", ["ERROR", "CRITICAL"]],
  ] as const)("minimum %s sends %j", (level, severity) => {
    expect(serverFilter({ ...all, level }, undefined)).toEqual({ severity });
  });

  test("a source and a known drone go to the server", () => {
    expect(serverFilter({ ...all, source: "kernel", device: "drn-0001" }, "drn-0001")).toEqual({ drone_id: "drn-0001", source: "kernel" });
  });
});
