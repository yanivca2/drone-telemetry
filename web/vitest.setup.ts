import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterAll, afterEach, beforeAll, expect } from "vitest";
import * as axeMatchers from "vitest-axe/matchers";

import { listen, server, takeUnhandled } from "./test/msw/server";

expect.extend(axeMatchers);

beforeAll(() => {
  listen();
});

afterEach(() => {
  // Vitest globals are off, so Testing Library cannot register its own cleanup.
  cleanup();
  server.resetHandlers();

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
