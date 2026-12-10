import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterAll, afterEach, beforeAll, expect, vi } from "vitest";
import * as axeMatchers from "vitest-axe/matchers";

import { listen, server, takeUnhandled } from "./test/msw/server";
import { location, resetLocation, router } from "./test/navigation";
import { fakeMatchMedia, resetViewport } from "./test/viewport";

expect.extend(axeMatchers);

// jsdom has no App Router mounted; components get the shared fake router.
vi.mock("next/navigation", () => ({
  useRouter: () => router,
  usePathname: () => location.pathname,
  useSearchParams: () => location.searchParams,
  // Next's own throws a signal its not-found boundary catches; tests see this one.
  notFound: () => {
    throw new Error("NEXT_NOT_FOUND");
  },
}));

// jsdom has no matchMedia; next-themes and sonner query the colour scheme,
// and the pages their width. Report a browser that prefers nothing, so the
// app's own default (dark) applies, and answer width queries from
// window.innerWidth (1024 px by default; test/viewport.ts changes it).
Object.defineProperty(window, "matchMedia", { configurable: true, value: fakeMatchMedia });

// jsdom has no pointer capture and no scrollIntoView; Radix's Select and
// menus call them on the pointer events the tests send.
Element.prototype.hasPointerCapture ??= () => false;
Element.prototype.setPointerCapture ??= () => {};
Element.prototype.releasePointerCapture ??= () => {};
Element.prototype.scrollIntoView ??= () => {};

// jsdom has no ResizeObserver; the virtualised lists only need it to exist.
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

beforeAll(() => {
  listen();
});

afterEach(() => {
  // Vitest globals are off, so Testing Library cannot register its own cleanup.
  cleanup();
  server.resetHandlers();
  vi.clearAllMocks();
  resetLocation();
  resetViewport();
  // The theme choice persists in localStorage; start each test from the default.
  localStorage.clear();
  document.documentElement.className = "";
  document.documentElement.removeAttribute("style");

  // A request without a handler fails the test, even if the code under test
  // swallowed the network error.
  const unhandled = takeUnhandled();
  if (unhandled.length > 0) {
    throw new Error(`Requests without an MSW handler: ${unhandled.join(", ")}`);
  }
});

afterAll(() => {
  server.close();
});
