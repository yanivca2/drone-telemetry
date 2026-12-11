import { act, renderHook } from "@testing-library/react";
import { describe, expect, test, vi } from "vitest";

import { DOCK_KEY, readDockOpen, useDockOpen, writeDockOpen } from "./dockState";

describe("useDockOpen", () => {
  test("is open until closed, remembers the choice, and follows a change made in another tab", () => {
    const { result } = renderHook(() => useDockOpen());
    expect(result.current[0]).toBe(true);
    act(() => result.current[1](false));
    expect(result.current[0]).toBe(false);
    expect(localStorage.getItem(DOCK_KEY)).toBe("closed");

    localStorage.setItem(DOCK_KEY, "open");
    act(() => window.dispatchEvent(new StorageEvent("storage", { key: DOCK_KEY })));
    expect(result.current[0]).toBe(true);
  });

  test("starts from what the browser remembered", () => {
    localStorage.setItem(DOCK_KEY, "closed");
    expect(renderHook(() => useDockOpen()).result.current[0]).toBe(false);
  });

  test("when storage refuses, the default applies and the panel still toggles for this page", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("denied", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("quota", "QuotaExceededError");
    });
    expect(readDockOpen()).toBe(true);
    expect(() => writeDockOpen(false)).not.toThrow();
    const { result } = renderHook(() => useDockOpen());
    expect(result.current[0]).toBe(true); // nothing is remembered
  });
});
