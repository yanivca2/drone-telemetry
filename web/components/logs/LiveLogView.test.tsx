import { render, screen, waitFor, within } from "@testing-library/react";
import { Activity, type ReactNode, StrictMode } from "react";
import { beforeEach, describe, expect, test, vi } from "vitest";

import { LiveSocketProvider } from "@/lib/liveSocket";
import { installFakeLiveServer } from "@/test/fakeLiveServer";
import { installScrollBox } from "@/test/scrollBox";

import { ConnectionBadge } from "../common/ConnectionBadge";
import { LiveLogView } from "./LiveLogView";

const URL = "ws://localhost:8080/ws";

let seq = 0;
function logEvent(message: string, level = "INFO") {
  seq += 1;
  return {
    type: "event",
    sub: "s1", // the view subscribes to logs first
    stream: "logs",
    seq,
    data: {
      drone_id: "drn-0001", boot_id: "b1", seq, source: "kernel", level,
      timestamp: "2026-12-08T12:00:01.250Z", error_code: 0, flow_id: seq, message,
    },
  };
}


/** The view on the app's live socket, with the top bar's badge. */
function withSocket(view: ReactNode) {
  return (
    <LiveSocketProvider url={URL}>
      <ConnectionBadge />
      {view}
    </LiveSocketProvider>
  );
}

async function renderLive() {
  const { server } = installFakeLiveServer(URL);
  render(withSocket(<LiveLogView />));
  await screen.findByText("Live");
  await waitFor(() => expect(server.received).toHaveLength(1));
  return server;
}

beforeEach(() => installScrollBox(600));

const lines = () => within(screen.getByRole("list", { name: "Log lines" })).getAllByRole("listitem");

describe("LiveLogView", () => {
  test("renders log lines from the socket, oldest first", async () => {
    const server = await renderLive();
    expect(screen.getByRole("heading", { name: "Live logs" })).toBeInTheDocument();
    expect(screen.getByText("Waiting for log lines…")).toBeInTheDocument();

    server.send(logEvent("boot ok"));
    server.send(logEvent("dma timeout", "ERROR"));

    await waitFor(() => expect(lines()).toHaveLength(2));
    const [first, second] = lines();
    expect(first).toHaveTextContent("boot ok");
    expect(second).toHaveTextContent("12:00:01.250drn-0001kernelERRORdma timeout");
  });

  test("ignores messages it does not understand", async () => {
    const server = await renderLive();
    server.send({ type: "resync", stream: "fleet" });
    server.send(logEvent("still works"));
    await screen.findByText("still works");
    expect(lines()).toHaveLength(1);
  });

  test("subscribes to every drone's logs, and ends it when unmounted", async () => {
    const { server } = installFakeLiveServer(URL);
    const { rerender } = render(withSocket(<LiveLogView />));
    await waitFor(() => expect(server.received).toEqual([{ type: "subscribe", sub: "s1", stream: "logs" }]));
    rerender(withSocket(null));
    await waitFor(() => expect(server.received.slice(1)).toEqual([{ type: "unsubscribe", sub: "s1" }]));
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
            <LiveLogView />
          </Activity>,
        )}
      </StrictMode>
    );
    // StrictMode subscribes twice before the socket opens, so read the IDs
    // the server was given.
    const subOf = (i: number) => (server.received[i] as { sub: string }).sub;
    const { rerender } = render(view("visible"));
    await waitFor(() => expect(server.received).toHaveLength(1));
    const logs = subOf(0);
    server.send({ ...logEvent("before hiding"), sub: logs });
    await screen.findByText("before hiding");

    rerender(view("hidden"));
    await waitFor(() => expect(server.received[1]).toEqual({ type: "unsubscribe", sub: logs }));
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
