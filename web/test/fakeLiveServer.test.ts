import { describe, expect, test } from "vitest";

import { installFakeLiveServer } from "./fakeLiveServer";

const URL = "ws://localhost:8080/ws";

function nextMessage(ws: WebSocket): Promise<unknown> {
  return new Promise((resolve) => {
    ws.addEventListener("message", (e) => resolve(JSON.parse(String(e.data))), { once: true });
  });
}

function opened(ws: WebSocket): Promise<void> {
  return new Promise((resolve) => ws.addEventListener("open", () => resolve(), { once: true }));
}

describe("FakeLiveServer", () => {
  test("exchanges JSON messages with a client using the global WebSocket", async () => {
    const { server } = installFakeLiveServer(URL);

    const ws = new WebSocket(URL);
    await opened(ws);
    expect(server.connections).toBe(1);

    ws.send(JSON.stringify({ type: "subscribe", stream: "logs" }));
    ws.send("not json");
    await expect.poll(() => server.received).toEqual([
      { type: "subscribe", stream: "logs" },
      "not json",
    ]);

    const message = nextMessage(ws);
    server.send({ type: "event", seq: 1 });
    await expect(message).resolves.toEqual({ type: "event", seq: 1 });
  });

  test("disconnectAll closes clients with the given code", async () => {
    const { server } = installFakeLiveServer(URL);

    const ws = new WebSocket(URL);
    await opened(ws);
    const closed = new Promise<number>((resolve) =>
      ws.addEventListener("close", (e) => resolve(e.code), { once: true }),
    );

    server.disconnectAll(1001);
    await expect(closed).resolves.toBe(1001);
    expect(server.connections).toBe(0);
  });

  test("a client closing itself is no longer counted", async () => {
    const { server } = installFakeLiveServer(URL);

    const ws = new WebSocket(URL);
    await opened(ws);
    ws.close();
    await expect.poll(() => server.connections).toBe(0);
  });

  test("restore puts the previous WebSocket back, and a second call does nothing", async () => {
    const original = globalThis.WebSocket;
    const { restore } = installFakeLiveServer(URL);
    expect(globalThis.WebSocket).not.toBe(original);

    restore();
    expect(globalThis.WebSocket).toBe(original);

    // A stale restore must not tear down a server installed after it.
    const second = installFakeLiveServer(URL);
    restore();
    expect(globalThis.WebSocket).not.toBe(original);
    const ws = new WebSocket(URL);
    await opened(ws);
    expect(second.server.connections).toBe(1);
  });

  test("a second server on the same URL fails and leaves the global untouched", () => {
    installFakeLiveServer(URL);
    const stubbed = globalThis.WebSocket;

    expect(() => installFakeLiveServer(URL)).toThrow();
    expect(globalThis.WebSocket).toBe(stubbed);
  });

  test("the previous test's server was removed automatically", () => {
    const original = globalThis.WebSocket;
    expect(() => installFakeLiveServer(URL)).not.toThrow();
    expect(globalThis.WebSocket).not.toBe(original);
  });
});
