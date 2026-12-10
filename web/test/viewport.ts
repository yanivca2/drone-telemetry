import { act } from "@testing-library/react";

/**
 * The matchMedia the tests install (vitest.setup.ts): it answers min-width
 * and max-width queries against window.innerWidth, and tells its listeners
 * when setViewportWidth changes it. jsdom's default width is 1024 px.
 */
const listeners = new Set<() => void>();

export function fakeMatchMedia(query: string): MediaQueryList {
  const min = /min-width:\s*(\d+)px/.exec(query);
  const max = /max-width:\s*(\d+)px/.exec(query);
  const matches = () => (min ? window.innerWidth >= Number(min[1]) : false) && (max ? window.innerWidth <= Number(max[1]) : true) && (min !== null || max !== null);
  const mql = {
    get matches() {
      return matches();
    },
    media: query,
    onchange: null,
    addEventListener: (_: string, fn: () => void) => void listeners.add(fn),
    removeEventListener: (_: string, fn: () => void) => void listeners.delete(fn),
    addListener: (fn: () => void) => void listeners.add(fn),
    removeListener: (fn: () => void) => void listeners.delete(fn),
    dispatchEvent: () => false,
  };
  return mql as unknown as MediaQueryList;
}

/** Resizes the window the components see to width pixels, as a user turning a phone would. */
export function setViewportWidth(width: number): void {
  Object.defineProperty(window, "innerWidth", { configurable: true, writable: true, value: width });
  act(() => {
    for (const fn of listeners) fn();
  });
}

/** Back to jsdom's default desktop width. */
export function resetViewport(): void {
  Object.defineProperty(window, "innerWidth", { configurable: true, writable: true, value: 1024 });
  for (const fn of listeners) fn();
}
