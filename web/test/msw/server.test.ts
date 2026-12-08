import { http, HttpResponse } from "msw";
import { expect, test } from "vitest";

import { server, takeUnhandled } from "./server";

test("a handler added with server.use answers fetch", async () => {
  server.use(http.get("http://localhost:8080/api/ping", () => HttpResponse.json({ ok: true })));

  const res = await fetch("http://localhost:8080/api/ping");
  await expect(res.json()).resolves.toEqual({ ok: true });
});

test("handlers added by a test are reset, and an unhandled request is refused and recorded", async () => {
  // MSW answers a refused request itself with a 500, so it never reaches the
  // network, even when a real server is listening on that port (as under make up).
  const res = await fetch("http://localhost:8080/api/ping");

  expect(res.status).toBe(500);
  expect(res.statusText).toBe("Unhandled Exception");
  // Taken here so this deliberate miss doesn't fail the test in afterEach.
  expect(takeUnhandled()).toEqual(["GET http://localhost:8080/api/ping"]);
});
