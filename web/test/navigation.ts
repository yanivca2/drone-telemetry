import { vi } from "vitest";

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
