import { render, screen, waitFor, within } from "@testing-library/react";
import { Activity, type ReactNode, StrictMode } from "react";
import { describe, expect, test, vi } from "vitest";

import { LiveSocketProvider } from "@/lib/liveSocket";
import { installFakeLiveServer } from "@/test/fakeLiveServer";

import { ConnectionBadge } from "./common/ConnectionBadge";
import { LiveFeed } from "./LiveFeed";
import { MAX_LINES } from "./useLiveFeed";

const URL = "ws://localhost:8080/ws";

let seq = 0;
function logEvent(message: string, level = "INFO") {
  seq += 1;
  return {
    type: "event",
    sub: "s1", // the feed subscribes to logs first
    stream: "logs",
    seq,
    data: {
      drone_id: "drn-0001", boot_id: "b1", seq, source: "kernel", level,
      timestamp: "2026-12-08T12:00:01.250Z", error_code: 0, flow_id: seq, message,
    },
  };
}

const frameEvent = {
  type: "event",
  sub: "s2",
  stream: "telemetry",
  seq: 99,
  data: {
    drone_id: "drn-0001", boot_id: "b1", seq: 3, timestamp: "2026-12-08T12:00:02.000Z",
    location: { lat: 52.37, lon: 4.89 }, battery_pct: 87.25, signal_dbm: -64.38, motor_temp_c: 41.5, status: "FLYING",
  },
};

/** The feed on the app's live socket, with the top bar's badge. */
function withSocket(feed: ReactNode) {
  return (
    <LiveSocketProvider url={URL}>
      <ConnectionBadge />
      {feed}
    </LiveSocketProvider>
  );
}

async function renderLive() {
  const { server } = installFakeLiveServer(URL);
  render(withSocket(<LiveFeed />));
  await screen.findByText("Live");
  await waitFor(() => expect(server.received).toHaveLength(2));
  return server;
}

describe("LiveFeed", () => {
  test("renders log lines from the socket, newest first", async () => {
    const server = await renderLive();
    expect(screen.getByText("Waiting for log lines…")).toBeInTheDocument();

    server.send(logEvent("boot ok"));
    server.send(logEvent("dma timeout", "ERROR"));

    const list = await screen.findByRole("list", { name: "Log lines" });
    await waitFor(() => expect(within(list).getAllByRole("listitem")).toHaveLength(2));
    const [first, second] = within(list).getAllByRole("listitem");
    expect(first).toHaveTextContent("12:00:01.250drn-0001ERRORdma timeout");
    expect(second).toHaveTextContent("boot ok");
  });

  test("colours known levels with the status tokens and leaves unknown ones plain", async () => {
    const server = await renderLive();
    server.send(logEvent("overheat", "CRITICAL"));
    server.send(logEvent("odd", "TRACE"));

    expect(await screen.findByText("CRITICAL")).toHaveClass("text-status-critical", "font-semibold");
    expect(await screen.findByText("TRACE")).toHaveClass("w-16", { exact: true });
  });

  test(`keeps only the newest ${MAX_LINES} lines`, async () => {
    const server = await renderLive();
    for (let i = 0; i < MAX_LINES + 25; i++) server.send(logEvent(`line ${i}`));

    await screen.findByText(`line ${MAX_LINES + 24}`);
    const list = screen.getByRole("list", { name: "Log lines" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(MAX_LINES);
    expect(screen.queryByText("line 24")).not.toBeInTheDocument();
    expect(screen.getByText("line 25")).toBeInTheDocument();
  });

  test("shows the latest telemetry frame", async () => {
    const server = await renderLive();
    expect(screen.getByText("No telemetry yet.")).toBeInTheDocument();

    server.send(frameEvent);

    const card = screen.getByRole("region", { name: "Latest telemetry" });
    await within(card).findByText("87.3%");
    for (const text of ["drn-0001", "FLYING", "41.5 °C", "-64 dBm", "52.3700, 4.8900", "12:00:02.000"]) {
      expect(within(card).getByText(text)).toBeInTheDocument();
    }
  });

  test("ignores messages it does not understand", async () => {
    const server = await renderLive();
    server.send({ type: "resync", stream: "fleet" });
    server.send(logEvent("still works"));
    await screen.findByText("still works");
    expect(within(screen.getByRole("list", { name: "Log lines" })).getAllByRole("listitem")).toHaveLength(1);
  });

  test("subscribes to every drone's logs and telemetry, and ends both when unmounted", async () => {
    const { server } = installFakeLiveServer(URL);
    const { rerender } = render(withSocket(<LiveFeed />));
    await waitFor(() =>
      expect(server.received).toEqual([
        { type: "subscribe", sub: "s1", stream: "logs" },
        { type: "subscribe", sub: "s2", stream: "telemetry" },
      ]),
    );
    rerender(withSocket(null));
    await waitFor(() =>
      expect(server.received.slice(2)).toEqual([
        { type: "unsubscribe", sub: "s1" },
        { type: "unsubscribe", sub: "s2" },
      ]),
    );
  });

  test("shows a line delivered twice twice, without duplicate React keys", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const server = await renderLive();
    const event = logEvent("retried");
    server.send(event);
    server.send(event);

    await waitFor(() => expect(screen.getAllByText("retried")).toHaveLength(2));
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  test("keeps its lines while hidden, and subscribes again when shown", async () => {
    const { server } = installFakeLiveServer(URL);
    const view = (mode: "visible" | "hidden") => (
      <StrictMode>
        {withSocket(
          <Activity mode={mode}>
            <LiveFeed />
          </Activity>,
        )}
      </StrictMode>
    );
    // StrictMode subscribes twice before the socket opens, so read the IDs
    // the server was given.
    const subOf = (i: number) => (server.received[i] as { sub: string }).sub;
    const { rerender } = render(view("visible"));
    await waitFor(() => expect(server.received).toHaveLength(2));
    const logs = subOf(0);
    server.send({ ...logEvent("before hiding"), sub: logs });
    await screen.findByText("before hiding");

    rerender(view("hidden"));
    await waitFor(() => expect(server.received[2]).toEqual({ type: "unsubscribe", sub: logs }));
    expect(server.connections).toBe(1); // the app's socket stays up

    rerender(view("visible"));
    // The live logs subscription: the last one made, and not ended since.
    const current = () => {
      const msgs = server.received as { type: string; sub: string; stream?: string }[];
      const made = msgs.filter((m) => m.type === "subscribe" && m.stream === "logs").at(-1)?.sub;
      return made && !msgs.some((m) => m.type === "unsubscribe" && m.sub === made) ? made : undefined;
    };
    await waitFor(() => expect(current()).not.toBe(logs));
    await waitFor(() => expect(current()).toBeDefined());
    expect(screen.getByText("before hiding")).toBeInTheDocument();
    server.send({ ...logEvent("after showing"), sub: current() });
    await screen.findByText("after showing");
  });
});
