import { afterEach, describe, expect, test, vi } from "vitest";

import { installFakeLiveServer } from "@/test/fakeLiveServer";

import { LiveSocket, backoffDelay } from "./socket";

const URL = "ws://localhost:8080/ws";

let socket: LiveSocket | undefined;
afterEach(() => socket?.stop());

/** Starts a LiveSocket with short backoffs against a fake server, and waits until it is live. */
async function start() {
  const { server } = installFakeLiveServer(URL);
  socket = new LiveSocket(URL, { minBackoffMs: 10, maxBackoffMs: 40, random: () => 1 }); // no jitter: exact waits
  socket.start();
  await vi.waitFor(() => expect(socket?.state).toBe("live"));
  return { server, socket };
}

function handlers() {
  return { onEvent: vi.fn(), onSkipped: vi.fn(), onResync: vi.fn() };
}

describe("backoffDelay", () => {
  test("doubles from the minimum up to the maximum, jittered down by up to half", () => {
    const top = () => 0.999_999;
    expect([0, 1, 2, 3, 4, 5, 6].map((n) => Math.round(backoffDelay(n, 500, 10_000, top)))).toEqual([500, 1000, 2000, 4000, 8000, 10000, 10000]);
    expect(backoffDelay(3, 500, 10_000, () => 0)).toBe(2000);
    const d = backoffDelay(1, 500, 10_000);
    expect(d).toBeGreaterThanOrEqual(500);
    expect(d).toBeLessThan(1000);
  });
});

describe("LiveSocket", () => {
  test("subscribes, shares a subscription between views, and ends it with the last one", async () => {
    const { server, socket } = await start();
    const a = handlers();
    const b = handlers();
    const stopA = socket.subscribe("logs", { drone_id: "drn-0042", severity: ["WARN", "CRITICAL"] }, a);
    const stopB = socket.subscribe("logs", { severity: ["CRITICAL", "WARN"], drone_id: "drn-0042" }, b); // the same, in another order
    const stopFleet = socket.subscribe("fleet", {}, handlers());
    await vi.waitFor(() =>
      expect(server.received).toEqual([
        { type: "subscribe", sub: "s1", stream: "logs", filter: { drone_id: "drn-0042", severity: ["WARN", "CRITICAL"] } },
        { type: "subscribe", sub: "s2", stream: "fleet" },
      ]),
    );

    server.send({ type: "event", sub: "s1", stream: "logs", seq: 1, data: { message: "hi" } });
    server.send({ type: "skipped", sub: "s1", stream: "logs", seq: 2, count: 7 });
    server.send({ type: "resync", sub: "s1", stream: "logs", seq: 3 });
    server.send({ type: "event", sub: "s9", stream: "logs", seq: 4, data: {} }); // not ours
    await vi.waitFor(() => expect(a.onResync).toHaveBeenCalledOnce());
    for (const h of [a, b]) {
      expect(h.onEvent).toHaveBeenCalledExactlyOnceWith({ message: "hi" });
      expect(h.onSkipped).toHaveBeenCalledExactlyOnceWith(7);
      expect(h.onResync).toHaveBeenCalledOnce();
    }

    stopA();
    stopA(); // twice is harmless
    expect(server.received).toHaveLength(2);
    stopB();
    stopFleet();
    await vi.waitFor(() =>
      expect(server.received.slice(2)).toEqual([
        { type: "unsubscribe", sub: "s1" },
        { type: "unsubscribe", sub: "s2" },
      ]),
    );
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 5, data: {} });
    await new Promise((r) => setTimeout(r, 20));
    expect(a.onEvent).toHaveBeenCalledOnce();
  });

  test("a handler without skipped or resync callbacks is fine", async () => {
    const { server, socket } = await start();
    const onEvent = vi.fn();
    socket.subscribe("logs", {}, { onEvent });
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "skipped", sub: "s1", stream: "logs", seq: 1, count: 2 });
    server.send({ type: "resync", sub: "s1", stream: "logs", seq: 2 });
    server.send({ type: "skipped", sub: "s1", stream: "logs", seq: 3 }); // no count: ignored
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 4, data: 1 });
    await vi.waitFor(() => expect(onEvent).toHaveBeenCalledWith(1));
  });

  test("ignores messages that are not JSON objects", async () => {
    const { server, socket } = await start();
    const h = handlers();
    socket.subscribe("logs", {}, h);
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    for (const raw of ["{", "null", "7"]) server.sendRaw(raw);
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 1, data: "ok" });
    await vi.waitFor(() => expect(h.onEvent).toHaveBeenCalledExactlyOnceWith("ok"));
    expect(h.onResync).not.toHaveBeenCalled();
  });

  test("a first message that is not seq 1 is a gap too", async () => {
    const { server, socket } = await start();
    const h = handlers();
    socket.subscribe("logs", {}, h);
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 2, data: 2 }); // seq 1 was lost
    await vi.waitFor(() => expect(h.onResync).toHaveBeenCalledOnce());
  });

  test("a seq gap tells every subscription to reload", async () => {
    const { server, socket } = await start();
    const logs = handlers();
    const fleet = handlers();
    socket.subscribe("logs", {}, logs);
    socket.subscribe("fleet", {}, fleet);
    await vi.waitFor(() => expect(server.received).toHaveLength(2));
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 1, data: 1 });
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 2, data: 2 });
    await vi.waitFor(() => expect(logs.onEvent).toHaveBeenCalledTimes(2));
    expect(fleet.onResync).not.toHaveBeenCalled();

    server.send({ type: "event", sub: "s1", stream: "logs", seq: 4, data: 4 }); // 3 never came
    await vi.waitFor(() => expect(fleet.onResync).toHaveBeenCalledOnce());
    expect(logs.onResync).toHaveBeenCalledOnce();
    expect(logs.onEvent).toHaveBeenCalledTimes(3);
  });

  test("reconnects with backoff, subscribes again and tells views to reload", async () => {
    const { server, socket } = await start();
    const states: string[] = [];
    const stopListening = socket.onState(() => states.push(socket.state));
    const h = handlers();
    socket.subscribe("fleet", {}, h);
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "event", sub: "s1", stream: "fleet", seq: 1, data: 1 });

    server.disconnectAll();
    await vi.waitFor(() => expect(socket.state).toBe("live"));
    await vi.waitFor(() => expect(server.received).toHaveLength(2));
    expect(server.received[1]).toEqual({ type: "subscribe", sub: "s1", stream: "fleet" });
    expect(h.onResync).toHaveBeenCalledOnce();
    expect(states).toEqual(["reconnecting", "live"]);

    // seq starts over on the new connection: 1 again is no gap.
    server.send({ type: "event", sub: "s1", stream: "fleet", seq: 1, data: 2 });
    await vi.waitFor(() => expect(h.onEvent).toHaveBeenCalledWith(2));
    expect(h.onResync).toHaveBeenCalledOnce();
    stopListening();
  });

  test("keeps retrying, with growing waits, while the server is away", async () => {
    const { server, socket } = await start();
    const timers = vi.spyOn(globalThis, "setTimeout");
    server.disconnectAll();
    server.stop(); // the server is gone: every attempt fails
    await vi.waitFor(() => {
      const waits = timers.mock.calls.map((c) => c[1]).filter((ms) => ms === 10 || ms === 20 || ms === 40);
      expect(waits.slice(0, 4)).toEqual([10, 20, 40, 40]);
    });
    expect(socket.state).toBe("reconnecting");
    timers.mockRestore();
  });

  test("subscriptions made while disconnected go out on connecting; ending one then sends nothing", async () => {
    const { server } = installFakeLiveServer(URL);
    socket = new LiveSocket(URL);
    const stopEarly = socket.subscribe("alerts", {}, handlers());
    stopEarly(); // before any connection: nothing to tell the server
    socket.subscribe("commands", { drone_id: "drn-0001" }, handlers());
    socket.start();
    socket.start(); // already running
    await vi.waitFor(() =>
      expect(server.received).toEqual([{ type: "subscribe", sub: "s2", stream: "commands", filter: { drone_id: "drn-0001" } }]),
    );
  });

  test("stop closes the connection for good, until started again", async () => {
    const { server, socket } = await start();
    socket.subscribe("fleet", {}, handlers());
    await vi.waitFor(() => expect(server.connections).toBe(1));
    socket.stop();
    expect(socket.state).toBe("connecting");
    await vi.waitFor(() => expect(server.connections).toBe(0));
    await new Promise((r) => setTimeout(r, 60));
    expect(server.connections).toBe(0);

    socket.start();
    await vi.waitFor(() => expect(socket.state).toBe("live"));
    await vi.waitFor(() => expect(server.received.filter((m) => (m as { type: string }).type === "subscribe")).toHaveLength(2));
  });
});
