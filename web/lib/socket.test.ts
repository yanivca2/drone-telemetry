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

/** A valid log line whose message is n, as the logs stream sends it. */
function log(n: number | string) {
  return { drone_id: "drn-0001", boot_id: "b1", seq: 1, source: "kernel", level: "INFO", timestamp: "2026-12-09T10:00:00Z", error_code: 0, flow_id: 0, message: String(n) };
}

/** A valid fleet delta for drone n. */
function delta(n: number | string) {
  return { kind: "drone", drone_id: `drn-${n}`, status: "ONLINE", open_alerts: 0, version: "2026-12-09T10:00:00Z" };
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

    server.send({ type: "event", sub: "s1", stream: "logs", seq: 1, data: log("hi") });
    server.send({ type: "skipped", sub: "s1", stream: "logs", seq: 2, count: 7 });
    server.send({ type: "resync", sub: "s1", stream: "logs", seq: 3 });
    server.send({ type: "event", sub: "s9", stream: "logs", seq: 4, data: log(0) }); // not ours
    await vi.waitFor(() => expect(a.onResync).toHaveBeenCalledOnce());
    for (const h of [a, b]) {
      expect(h.onEvent).toHaveBeenCalledExactlyOnceWith(log("hi"));
      expect(h.onSkipped).toHaveBeenCalledExactlyOnceWith(7);
      expect(h.onResync).toHaveBeenCalledExactlyOnceWith("resync");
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
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 5, data: log(0) });
    await new Promise((r) => setTimeout(r, 20));
    expect(a.onEvent).toHaveBeenCalledOnce();
  });

  test("counts its subscriptions", async () => {
    const { socket } = await start();
    expect(socket.subscriptions).toBe(0);
    const stopA = socket.subscribe("fleet", {}, handlers());
    const stopB = socket.subscribe("fleet", {}, handlers()); // shared: still one
    const stopC = socket.subscribe("alerts", {}, handlers());
    expect(socket.subscriptions).toBe(2);
    stopA();
    expect(socket.subscriptions).toBe(2);
    stopB();
    stopC();
    expect(socket.subscriptions).toBe(0);
  });

  test("remembers when the last message came, heartbeats included", async () => {
    const { server, socket } = await start();
    expect(socket.lastMessageAt).toBeUndefined();
    const before = Date.now();
    server.send({ type: "heartbeat", seq: 1 });
    await vi.waitFor(() => expect(socket.lastMessageAt).toBeGreaterThanOrEqual(before));
    const first = socket.lastMessageAt!;
    await new Promise((r) => setTimeout(r, 5));
    server.sendRaw("not json"); // a malformed message is still a message from the server
    await vi.waitFor(() => expect(socket.lastMessageAt).toBeGreaterThan(first));
  });

  test("a handler without skipped or resync callbacks is fine", async () => {
    const { server, socket } = await start();
    const onEvent = vi.fn();
    socket.subscribe("logs", {}, { onEvent });
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "skipped", sub: "s1", stream: "logs", seq: 1, count: 2 });
    server.send({ type: "resync", sub: "s1", stream: "logs", seq: 2 });
    server.send({ type: "skipped", sub: "s1", stream: "logs", seq: 3 }); // no count: ignored
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 4, data: log(1) });
    await vi.waitFor(() => expect(onEvent).toHaveBeenCalledWith(log(1)));
  });

  test("drops malformed messages, counts them and warns at most every 10 s; their seq still counts", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const now = vi.spyOn(Date, "now").mockReturnValue(1_000_000);
    const { server, socket } = await start();
    const h = handlers();
    const fleet = handlers();
    socket.subscribe("logs", {}, h);
    socket.subscribe("fleet", {}, fleet);
    await vi.waitFor(() => expect(server.received).toHaveLength(2));
    for (const raw of ["{", "null", "7", "[]"]) server.sendRaw(raw);
    const bad = [
      { type: "nonsense", sub: "s1", seq: 1 },
      { type: "event", sub: "s1", stream: "logs", seq: 2 }, // no data
      { type: "event", sub: "s1", stream: "logs", seq: 3, data: { ...log("x"), level: "LOUD" } },
      { type: "event", sub: "s1", stream: "logs", seq: 4, data: { ...log("x"), late: "yes" } },
      { type: "event", sub: "s1", stream: "logs", seq: 5, data: { ...log("x"), location: { lat: "52" } } },
      { type: "event", sub: "s2", stream: "fleet", seq: 6, data: { kind: "drones", drones: [{ kind: "drone" }] } },
      { type: "event", sub: "s2", stream: "fleet", seq: 7, data: { kind: "summary", total: "3" } },
      { type: "event", sub: "s2", stream: "fleet", seq: 8, data: "x" },
      { type: "skipped", sub: "s1", stream: "logs", seq: 9, count: 0 },
      { type: "heartbeat" }, // no seq
    ];
    for (const m of bad) server.send(m);
    server.send({ type: "heartbeat", seq: 10 });
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 11, data: log("ok") });
    await vi.waitFor(() => expect(h.onEvent).toHaveBeenCalledExactlyOnceWith(log("ok")));
    expect(socket.invalidMessages).toBe(4 + bad.length);
    expect(h.onResync).not.toHaveBeenCalled(); // the dropped ones used their seq numbers; a lost line needs no reload
    // Each of the fleet's three dropped events leaves its view behind: reload.
    expect(fleet.onResync).toHaveBeenCalledTimes(3);
    expect(fleet.onResync).toHaveBeenCalledWith("gap");
    expect(fleet.onEvent).not.toHaveBeenCalled();
    expect(warn).toHaveBeenCalledOnce();
    expect(warn.mock.calls[0][0]).toMatch(/^LiveSocket: dropped not JSON that does not follow the protocol \(1 dropped so far\)$/);

    now.mockReturnValue(1_010_000); // 10 s on
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 12, data: null });
    await vi.waitFor(() => expect(warn).toHaveBeenCalledTimes(2));
    expect(warn.mock.calls[1][0]).toContain("a logs event");
    warn.mockRestore();
    now.mockRestore();
  });

  test("accepts every valid kind of event data", async () => {
    const { server, socket } = await start();
    const got: Record<string, ReturnType<typeof vi.fn<(data: unknown) => void>>> = {};
    for (const stream of ["logs", "fleet", "telemetry", "alerts", "commands"] as const) {
      got[stream] = vi.fn<(data: unknown) => void>();
      socket.subscribe(stream, stream === "telemetry" ? { drone_id: "drn-0001" } : {}, { onEvent: got[stream] });
    }
    await vi.waitFor(() => expect(server.received).toHaveLength(5));
    const data = {
      s1: { ...log("full"), location: { lat: 52.1, lon: 4.9 }, firmware_ver: "1.0", late: true },
      s2: { kind: "drones", drones: [delta(1), { ...delta(2), flight_status: "FLYING", battery_pct: 50, motor_temp_c: 40, last_seen_at: "2026-12-09T10:00:00Z" }] },
      s3: { drone_id: "drn-0001", boot_id: "b1", seq: 3, timestamp: "2026-12-09T10:00:00Z", location: { lat: 52, lon: 5 }, battery_pct: 80, signal_dbm: -60, motor_temp_c: 40, status: "FLYING", class: "current" },
      s4: {
        kind: "alert", event: "acknowledged", alert_id: "a1", drone_id: "drn-0001", rule: "motor_overheat", severity: "CRITICAL", status: "ACKNOWLEDGED",
        opened_at: "2026-12-09T10:00:00Z", acknowledged_at: "2026-12-09T10:01:00Z", resolved_at: null, first_value: 86, last_value: 90, peak_value: 91,
        breach_count: 3, last_breach_at: "2026-12-09T10:00:30Z", version: "2026-12-09T10:01:00Z",
      },
      s5: {
        kind: "command", command_id: "c1", drone_id: "drn-0001", type: "SET_REPORTING_INTERVAL", params: { interval_ms: 500 }, status: "DELIVERED",
        created_at: "2026-12-09T10:00:00Z", expires_at: "2026-12-09T10:00:30Z", delivered_at: "2026-12-09T10:00:01Z", finished_at: null,
        detail: null, idempotency_key: "k1", late_result: { state: "completed", received_at: "2026-12-09T10:00:31Z" },
      },
    };
    let seq = 0;
    for (const [sub, d] of Object.entries(data)) server.send({ type: "event", sub, seq: ++seq, data: d });
    server.send({ type: "event", sub: "s2", seq: ++seq, data: delta(3) });
    server.send({ type: "event", sub: "s2", seq: ++seq, data: { kind: "summary", total: 3, online: 1, offline: 1, unknown: 1, open_alerts: 0, unacknowledged_alerts: 0, at: "2026-12-09T10:00:00Z" } });
    await vi.waitFor(() => expect(got.fleet).toHaveBeenCalledTimes(3));
    for (const stream of ["logs", "telemetry", "alerts", "commands"]) expect(got[stream]).toHaveBeenCalledOnce();
    expect(socket.invalidMessages).toBe(0);
  });

  test("a first message that is not seq 1 is a gap too", async () => {
    const { server, socket } = await start();
    const h = handlers();
    socket.subscribe("logs", {}, h);
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 2, data: log(2) }); // seq 1 was lost
    await vi.waitFor(() => expect(h.onResync).toHaveBeenCalledOnce());
  });

  test("a seq gap tells every subscription to reload", async () => {
    const { server, socket } = await start();
    const logs = handlers();
    const fleet = handlers();
    socket.subscribe("logs", {}, logs);
    socket.subscribe("fleet", {}, fleet);
    await vi.waitFor(() => expect(server.received).toHaveLength(2));
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 1, data: log(1) });
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 2, data: log(2) });
    await vi.waitFor(() => expect(logs.onEvent).toHaveBeenCalledTimes(2));
    expect(fleet.onResync).not.toHaveBeenCalled();

    server.send({ type: "event", sub: "s1", stream: "logs", seq: 4, data: log(4) }); // 3 never came
    await vi.waitFor(() => expect(fleet.onResync).toHaveBeenCalledExactlyOnceWith("gap"));
    expect(logs.onResync).toHaveBeenCalledExactlyOnceWith("gap");
    expect(logs.onEvent).toHaveBeenCalledTimes(3);
  });

  test("reconnects with backoff, subscribes again and tells views to reload", async () => {
    const { server, socket } = await start();
    const states: string[] = [];
    const stopListening = socket.onState(() => states.push(socket.state));
    const h = handlers();
    socket.subscribe("fleet", {}, h);
    await vi.waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "event", sub: "s1", stream: "fleet", seq: 1, data: delta(1) });

    server.disconnectAll();
    await vi.waitFor(() => expect(socket.state).toBe("live"));
    await vi.waitFor(() => expect(server.received).toHaveLength(2));
    expect(server.received[1]).toEqual({ type: "subscribe", sub: "s1", stream: "fleet" });
    expect(h.onResync).toHaveBeenCalledExactlyOnceWith("reconnect");
    expect(states).toEqual(["reconnecting", "live"]);

    // seq starts over on the new connection: 1 again is no gap.
    server.send({ type: "event", sub: "s1", stream: "fleet", seq: 1, data: delta(2) });
    await vi.waitFor(() => expect(h.onEvent).toHaveBeenCalledWith(delta(2)));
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
    server.send({ type: "event", sub: "s1", stream: "fleet", seq: 2, data: delta("still here") });
    await vi.waitFor(() => expect(fleet.onEvent).toHaveBeenCalledWith(delta("still here")));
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
