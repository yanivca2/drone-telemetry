import { describe, expect, test } from "vitest";

import { isNewer, mergeNewer, versionKey } from "./versions";

describe("versions", () => {
  test("compare to the nanosecond, with or without a fraction", () => {
    expect(isNewer("2026-12-09T10:00:00.000000001Z", "2026-12-09T10:00:00Z")).toBe(true);
    expect(isNewer("2026-12-09T10:00:00Z", "2026-12-09T10:00:00.000000001Z")).toBe(false);
    expect(isNewer("2026-12-09T10:00:00.5Z", "2026-12-09T10:00:00.499999999Z")).toBe(true);
    expect(isNewer("2026-12-09T10:00:01Z", "2026-12-09T10:00:00.999Z")).toBe(true);
    expect(isNewer("2026-12-09T10:00:00Z", "2026-12-09T10:00:00Z")).toBe(false);
    expect(versionKey("not a time")).toBe("not a time");
  });

  test("merge keeps the newer of each, and the same map when nothing changes", () => {
    const key = (d: { id: string }) => d.id;
    const current = mergeNewer(undefined, [
      { id: "a", version: "2026-12-09T10:00:02Z", v: 1 },
      { id: "b", version: "2026-12-09T10:00:02Z", v: 1 },
    ], key);
    expect(current.size).toBe(2);

    const older = mergeNewer(current, [{ id: "a", version: "2026-12-09T10:00:01Z", v: 0 }], key);
    expect(older).toBe(current);

    const next = mergeNewer(current, [
      { id: "a", version: "2026-12-09T10:00:03Z", v: 2 },
      { id: "c", version: "2026-12-09T10:00:00Z", v: 1 },
      { id: "a", version: "2026-12-09T10:00:02.5Z", v: 9 }, // older than the one just merged
    ], key);
    expect(next).not.toBe(current);
    expect([...next.values()].map((d) => `${d.id}${d.v}`)).toEqual(["a2", "b1", "c1"]);
    expect(current.get("a")?.v).toBe(1); // not mutated

    expect(mergeNewer(undefined, [], key).size).toBe(0);
  });
});
