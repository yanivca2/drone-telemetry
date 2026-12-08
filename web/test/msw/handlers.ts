import type { RequestHandler } from "msw";

/**
 * Default REST handlers shared by all component tests. Add one per server
 * endpoint as the dashboard starts calling it; a test can override any of
 * them with `server.use(...)`.
 */
export const handlers: RequestHandler[] = [];
