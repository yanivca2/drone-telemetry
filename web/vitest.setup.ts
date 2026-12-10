import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterAll, afterEach, beforeAll, expect, vi } from "vitest";
import * as axeMatchers from "vitest-axe/matchers";

import { listen, server, takeUnhandled } from "./test/msw/server";
import { location, resetLocation, router } from "./test/navigation";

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

// jsdom has no matchMedia; next-themes and sonner query the colour scheme.
// Report a browser that prefers nothing, so the app's own default (dark) applies.
Object.defineProperty(window, "matchMedia", {
  configurable: true,
  value: (query: string): MediaQueryList => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  }),
});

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
