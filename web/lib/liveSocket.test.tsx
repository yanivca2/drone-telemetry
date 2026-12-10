import { render, renderHook, screen, waitFor } from "@testing-library/react";
import { Activity, StrictMode, type ReactNode } from "react";
import { describe, expect, test, vi } from "vitest";

import { installFakeLiveServer } from "@/test/fakeLiveServer";

import { LiveSocketProvider, useConnectionState, useLastMessageAt, useLiveSocket, useLiveStream, useSubscriptionCount } from "./liveSocket";
import { LiveSocket, type StreamFilter } from "./socket";

const URL = "ws://localhost:8080/ws";

function State() {
  return <p>{useConnectionState()}</p>;
}

describe("LiveSocketProvider", () => {
  test("connects while mounted and closes when unmounted", async () => {
    const { server } = installFakeLiveServer(URL);
    const { unmount } = render(
      <StrictMode>
        <LiveSocketProvider url={URL}>
          <State />
        </LiveSocketProvider>
      </StrictMode>,
    );
    await screen.findByText("live");
    expect(server.connections).toBe(1);
    // The last message's time comes from the provider's socket.
    const hook = renderHook(() => useLastMessageAt(), { wrapper: ({ children }) => <LiveSocketProvider url={URL}>{children}</LiveSocketProvider> });
    expect(hook.result.current).toBeUndefined();
    await waitFor(() => expect(server.connections).toBe(2)); // the hook's own provider connected too
    server.send({ type: "heartbeat", seq: 1 });
    await waitFor(() => {
      hook.rerender();
      expect(hook.result.current).toBeTypeOf("number");
    });
    hook.unmount();
    unmount();
    await waitFor(() => expect(server.connections).toBe(0));
  });

  test("the state is connecting outside a provider, and the socket is required", () => {
    render(<State />);
    expect(screen.getByText("connecting")).toBeInTheDocument();
    expect(renderHook(() => useLastMessageAt()).result.current).toBeUndefined();
    expect(renderHook(() => useSubscriptionCount()).result.current).toBe(0);
    vi.spyOn(console, "error").mockImplementation(() => {});
    expect(() => renderHook(() => useLiveSocket())).toThrow("needs a LiveSocketProvider");
  });
});

test("the server render shows connecting", async () => {
  const { renderToString } = await import("react-dom/server");
  expect(renderToString(<LiveSocketProvider url={URL} socket={new LiveSocket(URL)}><State /></LiveSocketProvider>)).toContain("connecting");
});

describe("useLiveStream", () => {
  function Stream({ filter, label, onEvent }: { filter?: StreamFilter; label: string; onEvent: (d: unknown) => void }) {
    useLiveStream("logs", filter, { onEvent: (d) => onEvent(`${label}:${(d as { message: string }).message}`) });
    return null;
  }

  test("subscribes while shown, follows new handlers without resubscribing, and resubscribes on a new filter", async () => {
    const { server } = installFakeLiveServer(URL);
    const socket = new LiveSocket(URL);
    const seen: unknown[] = [];
    const onEvent = (d: unknown) => seen.push(d);
    const view = (mode: "visible" | "hidden", label: string, filter?: StreamFilter): ReactNode => (
      <LiveSocketProvider url={URL} socket={socket}>
        <Activity mode={mode}>
          <Stream filter={filter} label={label} onEvent={onEvent} />
        </Activity>
      </LiveSocketProvider>
    );
    const { rerender } = render(view("visible", "a"));
    await waitFor(() => expect(server.received).toEqual([{ type: "subscribe", sub: "s1", stream: "logs" }]));

    rerender(view("visible", "b")); // new handler, same filter
    server.send({ type: "event", sub: "s1", stream: "logs", seq: 1, data: { drone_id: "d", boot_id: "b", seq: 1, source: "kernel", level: "INFO", timestamp: "t", error_code: 0, flow_id: 0, message: "1" } });
    await waitFor(() => expect(seen).toEqual(["b:1"]));
    expect(server.received).toHaveLength(1);

    rerender(view("visible", "b", { drone_id: "drn-0001" }));
    await waitFor(() =>
      expect(server.received.slice(1)).toEqual([
        { type: "unsubscribe", sub: "s1" },
        { type: "subscribe", sub: "s2", stream: "logs", filter: { drone_id: "drn-0001" } },
      ]),
    );

    rerender(view("hidden", "b", { drone_id: "drn-0001" })); // the page is hidden: no subscription
    await waitFor(() => expect(server.received.at(-1)).toEqual({ type: "unsubscribe", sub: "s2" }));
    rerender(view("visible", "b", { drone_id: "drn-0001" }));
    await waitFor(() => expect(server.received.at(-1)).toEqual({ type: "subscribe", sub: "s3", stream: "logs", filter: { drone_id: "drn-0001" } }));
  });

  test("passes skipped and resync on", async () => {
    const { server } = installFakeLiveServer(URL);
    const onSkipped = vi.fn();
    const onResync = vi.fn();
    function Both() {
      useLiveStream("logs", undefined, { onEvent: () => {}, onSkipped, onResync });
      return null;
    }
    function EventsOnly() {
      useLiveStream("logs", undefined, { onEvent: () => {} });
      return null;
    }
    render(
      <LiveSocketProvider url={URL}>
        <Both />
        <EventsOnly />
      </LiveSocketProvider>,
    );
    await waitFor(() => expect(server.received).toHaveLength(1));
    server.send({ type: "skipped", sub: "s1", stream: "logs", seq: 1, count: 3 });
    server.send({ type: "resync", sub: "s1", stream: "logs", seq: 2 });
    await waitFor(() => expect(onResync).toHaveBeenCalledExactlyOnceWith("resync"));
    expect(onSkipped).toHaveBeenCalledExactlyOnceWith(3);
  });

  test("returns the server's refusal, until the subscription changes", async () => {
    const { server } = installFakeLiveServer(URL);
    const onError = vi.fn();
    function Telemetry({ drone }: { drone?: string }) {
      const { error } = useLiveStream("telemetry", drone ? { drone_id: drone } : undefined, { onEvent: () => {}, onError });
      return <p>{error ? `${error.code}: ${error.message}` : "no error"}</p>;
    }
    const { rerender } = render(
      <LiveSocketProvider url={URL}>
        <Telemetry />
      </LiveSocketProvider>,
    );
    await waitFor(() => expect(server.received).toHaveLength(1));
    expect(screen.getByText("no error")).toBeInTheDocument();
    server.send({ type: "error", sub: "s1", seq: 1, code: "telemetry_requires_drone_id", message: "one drone" });
    await screen.findByText("telemetry_requires_drone_id: one drone");
    expect(onError).toHaveBeenCalledOnce();

    rerender(
      <LiveSocketProvider url={URL}>
        <Telemetry drone="drn-0001" />
      </LiveSocketProvider>,
    );
    await screen.findByText("no error");
    await waitFor(() => expect(server.received.at(-1)).toEqual({ type: "subscribe", sub: "s2", stream: "telemetry", filter: { drone_id: "drn-0001" } }));

    // Back to every drone: a new subscription, with no stale error.
    rerender(
      <LiveSocketProvider url={URL}>
        <Telemetry />
      </LiveSocketProvider>,
    );
    await waitFor(() => expect(server.received.at(-1)).toEqual({ type: "subscribe", sub: "s3", stream: "telemetry" }));
    expect(screen.getByText("no error")).toBeInTheDocument();
  });
});
