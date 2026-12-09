import { Server, WebSocket as MockWebSocket } from "mock-socket";
import { onTestFinished } from "vitest";

/**
 * A fake of the server's WebSocket endpoint for testing the dashboard's
 * LiveSocket client. Create it with installFakeLiveServer, which also points
 * the global WebSocket at it; on its own, nothing would connect to it.
 */
export class FakeLiveServer {
  /** Every message received from clients, JSON-decoded when possible, in order. */
  readonly received: unknown[] = [];
  private readonly server: Server;
  private readonly sockets = new Set<ReturnType<Server["clients"]>[number]>();

  constructor(readonly url: string) {
    // mock: false, because installFakeLiveServer manages the global WebSocket
    // (MSW makes it read-only, so mock-socket's own assignment would throw).
    this.server = new Server(url, { mock: false });
    this.server.on("connection", (socket) => {
      this.sockets.add(socket);
      socket.on("message", (data) => {
        this.received.push(decode(data));
      });
      socket.on("close", () => {
        this.sockets.delete(socket);
      });
    });
  }

  /** Number of clients currently connected. */
  get connections(): number {
    return this.sockets.size;
  }

  /** Sends message, JSON-encoded, to every connected client. */
  send(message: unknown): void {
    const data = JSON.stringify(message);
    for (const socket of this.sockets) socket.send(data);
  }

  /** Sends data as it is, not JSON-encoded, to every connected client. */
  sendRaw(data: string): void {
    for (const socket of this.sockets) socket.send(data);
  }

  /** Closes every client connection with the given code, as a server restart would. */
  disconnectAll(code = 1001, reason = "going away"): void {
    for (const socket of this.sockets) socket.close({ code, reason, wasClean: true });
    this.sockets.clear();
  }

  /** Shuts the fake server down. */
  stop(): void {
    this.server.stop();
  }
}

function decode(data: unknown): unknown {
  if (typeof data !== "string") return data;
  try {
    return JSON.parse(data);
  } catch {
    return data;
  }
}

/**
 * Starts a FakeLiveServer at url and points the global WebSocket at it, for
 * the current test only: both are undone automatically when the test ends.
 * Call restore() to undo them earlier, for example to simulate the server
 * going away; calling it again does nothing.
 *
 * MSW (vitest.setup.ts) installs its own read-only global WebSocket, so this
 * redefines the property rather than assigning it (as vi.stubGlobal would).
 */
export function installFakeLiveServer(url: string): {
  server: FakeLiveServer;
  restore: () => void;
} {
  const previous = Object.getOwnPropertyDescriptor(globalThis, "WebSocket");
  Object.defineProperty(globalThis, "WebSocket", {
    value: MockWebSocket,
    configurable: true,
    writable: true,
  });
  const restoreGlobal = () => {
    if (previous) Object.defineProperty(globalThis, "WebSocket", previous);
    else delete (globalThis as { WebSocket?: unknown }).WebSocket;
  };

  let server: FakeLiveServer;
  try {
    server = new FakeLiveServer(url);
  } catch (err) {
    restoreGlobal();
    throw err;
  }

  let restored = false;
  const restore = () => {
    if (restored) return;
    restored = true;
    server.stop();
    restoreGlobal();
  };
  onTestFinished(restore);
  return { server, restore };
}
