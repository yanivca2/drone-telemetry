import { describe, expect, test } from "vitest";

import { type LogFilters, defaultLevel, parseLogFilters, serverFilter, writeLogFilters } from "./logFilters";

const all: LogFilters = { level: "info", source: "all", device: "" };

describe("log filters in the URL", () => {
  test("default to everything", () => {
    expect(parseLogFilters(new URLSearchParams())).toEqual(all);
  });

  test("read what they know and ignore the rest", () => {
    expect(parseLogFilters(new URLSearchParams("severity=warn&source=kernel&device=drn-0042"))).toEqual({ level: "warn", source: "kernel", device: "drn-0042" });
    expect(parseLogFilters(new URLSearchParams("severity=loud&source=server"))).toEqual(all);
  });

  test("read the old name of All, and Critical as its own level", () => {
    expect(parseLogFilters(new URLSearchParams("severity=debug")).level).toBe("all");
    expect(parseLogFilters(new URLSearchParams("severity=critical")).level).toBe("critical");
  });

  test("write round-trips, leaving defaults out and other params alone", () => {
    const f: LogFilters = { level: "err", source: "agent", device: "drn" };
    const written = writeLogFilters(new URLSearchParams("status=online"), f);
    expect(written.toString()).toBe("status=online&severity=err&source=agent&device=drn");
    expect(parseLogFilters(written)).toEqual(f);
    expect(writeLogFilters(written, all).toString()).toBe("status=online");
  });
});

describe("a view's default level", () => {
  test("is Warn+ fleet-wide and Info+ for one drone", () => {
    expect(defaultLevel(false)).toBe("warn");
    expect(defaultLevel(true)).toBe("info");
  });

  test("applies when the URL names none, and stays out of the URL", () => {
    expect(parseLogFilters(new URLSearchParams(), "warn").level).toBe("warn");
    expect(parseLogFilters(new URLSearchParams("severity=info"), "warn").level).toBe("info");
    expect(parseLogFilters(new URLSearchParams("severity=debug"), "warn").level).toBe("all"); // the old name of All
    expect(parseLogFilters(new URLSearchParams("severity=loud"), "warn").level).toBe("warn");
    expect(writeLogFilters(new URLSearchParams(), { ...all, level: "warn" }, "warn").toString()).toBe("");
    expect(writeLogFilters(new URLSearchParams(), all, "warn").toString()).toBe("severity=info");
  });
});

describe("serverFilter", () => {
  test("Info+ sends INFO and up; All sends no filter, so every line comes", () => {
    expect(serverFilter(all, undefined)).toEqual({ severity: ["INFO", "WARN", "ERROR", "CRITICAL"] });
    expect(serverFilter({ ...all, level: "all" }, undefined)).toEqual({});
    expect(serverFilter({ ...all, level: "all", source: "agent" }, "drn-0001")).toEqual({ drone_id: "drn-0001", source: "agent" });
  });

  test.each([
    ["info", ["INFO", "WARN", "ERROR", "CRITICAL"]],
    ["warn", ["WARN", "ERROR", "CRITICAL"]],
    ["err", ["ERROR", "CRITICAL"]],
    ["critical", ["CRITICAL"]],
  ] as const)("minimum %s sends %j", (level, severity) => {
    expect(serverFilter({ ...all, level }, undefined)).toEqual({ severity });
  });

  test("a source and a known drone go to the server", () => {
    expect(serverFilter({ ...all, source: "kernel", device: "drn-0001" }, "drn-0001")).toEqual({ drone_id: "drn-0001", severity: ["INFO", "WARN", "ERROR", "CRITICAL"], source: "kernel" });
  });
});
