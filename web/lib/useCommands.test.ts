import { describe, expect, test } from "vitest";

import { command } from "@/test/fixtures";

import { COMMAND_LIMIT, mergeCommands } from "./useCommands";

describe("mergeCommands", () => {
  test("keeps each command at its furthest state, whatever the order copies arrive in", () => {
    const pending = command("c1");
    const delivered = command("c1", { status: "DELIVERED" });
    const done = command("c1", { status: "COMPLETED" });
    const late = command("c1", { status: "FAILED" }); // another final state: not further along
    const a = mergeCommands(undefined, [done, pending, delivered, late]);
    const b = mergeCommands(undefined, [pending, delivered, done]);
    expect(a.get("c1")).toEqual(done);
    expect(b.get("c1")).toEqual(done);
  });

  test("keeps the newest COMMAND_LIMIT", () => {
    const many = Array.from({ length: COMMAND_LIMIT + 5 }, (_, i) => command(`c${String(i).padStart(2, "0")}`, { created_at: `2026-12-09T10:00:${String(i).padStart(2, "0")}Z` }));
    const m = mergeCommands(undefined, many);
    expect(m.size).toBe(COMMAND_LIMIT);
    expect(m.has("c00")).toBe(false);
    expect(m.has(`c${COMMAND_LIMIT + 4}`)).toBe(true);
  });

  test("returns the same map when nothing changed", () => {
    const m = mergeCommands(undefined, [command("c1", { status: "DELIVERED" })]);
    expect(mergeCommands(m, [command("c1")])).toBe(m);
    expect(mergeCommands(m, [])).toBe(m);
    expect(mergeCommands(m, [command("c2")]).size).toBe(2);
  });
});
