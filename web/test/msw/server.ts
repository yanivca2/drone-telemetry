import { setupServer } from "msw/node";

import { handlers } from "./handlers";

/** The MSW server for component tests, started in vitest.setup.ts. */
export const server = setupServer(...handlers);

/**
 * Requests that reached MSW without a handler during the current test.
 * vitest.setup.ts fails the test if any are left when it ends; a test that
 * makes one on purpose removes it with takeUnhandled().
 */
const unhandled: string[] = [];

/** Starts the server, refusing and recording requests that have no handler. */
export function listen(): void {
  server.listen({
    onUnhandledFrame: ({ frame }) => {
      const description = describeFrame(frame);
      unhandled.push(description);
      // Throwing refuses the request with a network error. (defaults.error()
      // only prints, and the request would still reach the real network.)
      throw new Error(`[MSW] no handler for ${description}`);
    },
  });
}

/** Returns and clears the unhandled requests recorded so far. */
export function takeUnhandled(): string[] {
  return unhandled.splice(0);
}

function describeFrame(frame: { protocol: string; data: unknown }): string {
  const data = frame.data as { request?: Request; connection?: { client?: { url?: URL } } };
  if (data.request) return `${data.request.method} ${data.request.url}`;
  const url = data.connection?.client?.url;
  return url ? `${frame.protocol} ${url.href}` : frame.protocol;
}
