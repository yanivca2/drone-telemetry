import { describe, expect, test } from "vitest";

import { isDroneId } from "./droneId";

describe("isDroneId", () => {
  test.each(["drn-0042", "D", "7", "a.b_c-d", "x".repeat(64)])("accepts %s", (id) => {
    expect(isDroneId(id)).toBe(true);
  });

  test.each(["", "-drn", ".drn", "_drn", "drn 42", "drn/42", "drñ", "x".repeat(65)])("rejects %j", (id) => {
    expect(isDroneId(id)).toBe(false);
  });
});
