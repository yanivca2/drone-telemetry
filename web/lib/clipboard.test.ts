import { toast } from "sonner";
import { afterEach, expect, test, vi } from "vitest";

import { copyText } from "./clipboard";

afterEach(() => vi.restoreAllMocks());

test("copies and says so", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const said = vi.spyOn(toast, "error");
  expect(await copyText("37e5", "Boot ID")).toBe(true);
  expect(writeText).toHaveBeenCalledWith("37e5");
  expect(said).not.toHaveBeenCalled();
});

test("says when the browser refuses", async () => {
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: vi.fn().mockRejectedValue(new Error("denied")) } });
  const said = vi.spyOn(toast, "error");
  expect(await copyText("x", "Coordinates")).toBe(false);
  expect(said).toHaveBeenCalledWith("Could not copy the coordinates");
});
