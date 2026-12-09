import { vi } from "vitest";

/**
 * The current URL as components see it in tests: vitest.setup.ts serves it
 * through usePathname and useSearchParams (one stable object, as Next's own
 * hooks return between navigations). Set it before rendering; it is reset
 * after each test.
 */
export const location = {
  pathname: "/",
  searchParams: new URLSearchParams(),
};

/** Resets location to the fleet page with no search params. */
export function resetLocation(): void {
  location.pathname = "/";
  location.searchParams = new URLSearchParams();
}

/**
 * The App Router as components see it in tests: vitest.setup.ts mocks
 * next/navigation with it, since jsdom has no app router mounted. Assert on
 * its calls; they are reset after each test.
 */
export const router = {
  push: vi.fn(),
  replace: vi.fn(),
  prefetch: vi.fn(),
  back: vi.fn(),
  forward: vi.fn(),
  refresh: vi.fn(),
};
