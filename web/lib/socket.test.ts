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

  test("a refused subscription gets the error, is not tried again, and the rest carries on", async () => {
    const { server, socket } = await start();
    const states: string[] = [];
    socket.onState(() => states.push(socket.state));
    const fleet = handlers();
    const telemetry = { ...handlers(), onError: vi.fn() };
    socket.subscribe("fleet", {}, fleet);
    socket.subscribe("telemetry", {}, telemetry);
    await vi.waitFor(() => expect(server.received).toHaveLength(2));
    server.send({ type: "error", sub: "s2", seq: 1, code: "telemetry_requires_drone_id", message: "needs filter.drone_id" });
    server.send({ type: "event", sub: "s1", stream: "fleet", seq: 2, data: "still here" });
    await vi.waitFor(() => expect(fleet.onEvent).toHaveBeenCalledWith("still here"));
    expect(telemetry.onError).toHaveBeenCalledExactlyOnceWith({ code: "telemetry_requires_drone_id", message: "needs filter.drone_id" });
    expect(states).toEqual([]); // no reconnect
    expect(server.connections).toBe(1);

    // Another view asking the same is told at once, and nothing is sent.
    const late = { ...handlers(), onError: vi.fn() };
    const stopLate = socket.subscribe("telemetry", {}, late);
    await vi.waitFor(() => expect(late.onError).toHaveBeenCalledOnce());

    // A reconnect subscribes the fleet again, not the refused one.
    server.disconnectAll();
    await vi.waitFor(() => expect(server.received).toHaveLength(3));
    expect(server.received[2]).toEqual({ type: "subscribe", sub: "s1", stream: "fleet" });

    // Ending it sends no unsubscribe: the server has no such subscription.
    stopLate();
    socket.subscribe("telemetry", {}, handlers())(); // ends the last view of it
    await Promise.resolve();
    expect(server.received).toHaveLength(3);
  });

  test("an error with no code or message still reaches the view", async () => {
    const { server, socket } = await start();
    const h = { ...handlers(), onError: vi.fn() };
    socket.subscribe("logs", {}, h);
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "error", sub: "s1", seq: 1 });
    await vi.waitFor(() => expect(h.onError).toHaveBeenCalledWith({ code: "error", message: "" }));
    server.send({ type: "error", sub: "s1", seq: 2 }); // a view without onError is fine too
  });

  test("heartbeats keep a quiet connection up; silence reconnects at once", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      const { server } = installFakeLiveServer(URL);
      socket = new LiveSocket(URL, { minBackoffMs: 10, maxBackoffMs: 10, random: () => 1, idleTimeoutMs: 30_000 });
      const states: string[] = [];
      socket.onState(() => states.push(socket!.state));
      socket.start();
      await vi.advanceTimersByTimeAsync(50); // the fake server's connect
      expect(socket.state).toBe("live");
      socket.subscribe("alerts", {}, handlers()); // a quiet stream

      // A heartbeat every 15 s keeps it up, however long.
      for (let seq = 1; seq <= 4; seq++) {
        await vi.advanceTimersByTimeAsync(15_000);
        server.send({ type: "heartbeat", seq });
        await vi.advanceTimersByTimeAsync(0);
      }
      expect(states).toEqual(["live"]);

      // Then silence: just short of the timeout nothing happens; at it, the
      // socket gives up straight away, not after a closing handshake.
      await vi.advanceTimersByTimeAsync(29_990);
      expect(states).toEqual(["live"]);
      await vi.advanceTimersByTimeAsync(20);
      expect(states.slice(1, 2)).toEqual(["reconnecting"]);
      await vi.advanceTimersByTimeAsync(100); // the backoff and the new connect
      expect(states).toEqual(["live", "reconnecting", "live"]);
    } finally {
      vi.useRealTimers();
    }
  });

  test("a view that leaves before its refusal is told hears nothing", async () => {
    const { server, socket } = await start();
    socket.subscribe("telemetry", {}, handlers());
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "error", sub: "s1", seq: 1, code: "telemetry_requires_drone_id", message: "x" });
    await new Promise((r) => setTimeout(r, 20));
    const onError = vi.fn();
    socket.subscribe("telemetry", {}, { onEvent: () => {}, onError })(); // joins and leaves in one tick
    await Promise.resolve();
    expect(onError).not.toHaveBeenCalled();
  });

});
