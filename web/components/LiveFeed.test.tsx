import { render, screen, waitFor, within } from "@testing-library/react";
import { Activity, type ReactNode, StrictMode } from "react";
import { describe, expect, test, vi } from "vitest";

import { ConnectionProvider } from "@/lib/connection";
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
  stream: "telemetry",
  seq: 99,
  data: {
    drone_id: "drn-0001", boot_id: "b1", seq: 3, timestamp: "2026-12-08T12:00:02.000Z",
    location: { lat: 52.37, lon: 4.89 }, battery_pct: 87.25, signal_dbm: -64.38, motor_temp_c: 41.5, status: "FLYING",
  },
};

/** The feed reports its connection to the shell, so render it with the top bar's badge. */
function withBadge(feed: ReactNode) {
  return (
    <ConnectionProvider>
      <ConnectionBadge />
      {feed}
    </ConnectionProvider>
  );
}

async function renderLive() {
  const { server } = installFakeLiveServer(URL);
  render(withBadge(<LiveFeed url={URL} />));
  await screen.findByText("Live");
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

  test("subscribes to every drone's logs and telemetry, again after reconnecting", async () => {
    const server = await renderLive();
    const subscriptions = [
      { type: "subscribe", sub: "logs", stream: "logs" },
      { type: "subscribe", sub: "telemetry", stream: "telemetry" },
    ];
    await waitFor(() => expect(server.received).toEqual(subscriptions));
    server.disconnectAll();
    await screen.findByText("Reconnecting…");
    await screen.findByText("Live", {}, { timeout: 3000 });
    await waitFor(() => expect(server.received).toEqual([...subscriptions, ...subscriptions]));
  });

  test("reconnects after the server drops the connection", async () => {
    const server = await renderLive();
    server.disconnectAll();
    await screen.findByText("Reconnecting…");

    await screen.findByText("Live", {}, { timeout: 3000 });
    expect(server.connections).toBe(1);
    server.send(logEvent("after reconnect"));
    await screen.findByText("after reconnect");
  });

  test("closes its socket when unmounted", async () => {
    const { server } = installFakeLiveServer(URL);
    const { unmount } = render(withBadge(<LiveFeed url={URL} />));
    await screen.findByText("Live");
    unmount();
    await waitFor(() => expect(server.connections).toBe(0));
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

  test("keeps its lines while hidden and reconnects once when shown again", async () => {
    const { server } = installFakeLiveServer(URL);
    const view = (mode: "visible" | "hidden") => (
      <StrictMode>
        {withBadge(
          <Activity mode={mode}>
            <LiveFeed url={URL} />
          </Activity>,
        )}
      </StrictMode>
    );
    const { rerender } = render(view("visible"));
    await screen.findByText("Live");
    expect(server.connections).toBe(1);
    server.send(logEvent("before hiding"));
    await screen.findByText("before hiding");

    rerender(view("hidden"));
    await waitFor(() => expect(server.connections).toBe(0));
    expect(screen.getByRole("status", { name: "Connection" })).toHaveTextContent("Not live");

    rerender(view("visible"));
    await screen.findByText("Live");
    expect(server.connections).toBe(1);
    expect(screen.getByText("before hiding")).toBeInTheDocument();
    server.send(logEvent("after showing"));
    await screen.findByText("after showing");
  });
});
