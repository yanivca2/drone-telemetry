import { act, renderHook } from "@testing-library/react";
import { describe, expect, test, vi } from "vitest";

import { DOCK_KEY, readDockOpen, useDockOpen, writeDockOpen } from "./dockState";

describe("useDockOpen", () => {
  test("is closed until opened, remembers the choice, and follows a change made in another tab", () => {
    const { result } = renderHook(() => useDockOpen());
    expect(result.current[0]).toBe(false);
    act(() => result.current[1](true));
    expect(result.current[0]).toBe(true);
    expect(localStorage.getItem(DOCK_KEY)).toBe("open");

    localStorage.setItem(DOCK_KEY, "closed");
    act(() => window.dispatchEvent(new StorageEvent("storage", { key: DOCK_KEY })));
    expect(result.current[0]).toBe(false);
  });

  test("starts from what the browser remembered", () => {
    localStorage.setItem(DOCK_KEY, "open");
    expect(renderHook(() => useDockOpen()).result.current[0]).toBe(true);
  });

  test("when storage refuses, the default applies and the panel still toggles for this page", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("denied", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("quota", "QuotaExceededError");
    });
    expect(readDockOpen()).toBe(false);
    expect(() => writeDockOpen(true)).not.toThrow();
    const { result } = renderHook(() => useDockOpen());
    expect(result.current[0]).toBe(false); // nothing is remembered
  });
});
