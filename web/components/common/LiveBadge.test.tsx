import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";

import { LiveSocketProvider } from "@/lib/liveSocket";
import { LiveSocket } from "@/lib/socket";
import { installFakeLiveServer } from "@/test/fakeLiveServer";

import { LiveBadge } from "./LiveBadge";

const URL = "ws://localhost:8080/ws";

afterEach(() => vi.useRealTimers());

describe("LiveBadge", () => {
  test("follows the socket: connecting, live with the last update's age, reconnecting, live", async () => {
    const { server } = installFakeLiveServer(URL);
    render(
      <LiveSocketProvider url={URL} socket={new LiveSocket(URL, { minBackoffMs: 200 })}>
        <LiveBadge />
      </LiveSocketProvider>,
    );
    const badge = screen.getByRole("status", { name: "Connection" });
    expect(badge).toHaveTextContent("Connecting…");
    expect(badge).toHaveAttribute("data-state", "connecting");
    expect(badge).toHaveClass("text-muted-foreground");
    await waitFor(() => expect(badge).toHaveTextContent(/^Live$/)); // nothing received yet
    expect(badge).toHaveAttribute("data-state", "live");
    expect(badge).toHaveClass("text-status-nominal");

    server.send({ type: "heartbeat", seq: 1 });
    await waitFor(() => expect(badge).toHaveTextContent(/^Live · updated (just now|1 s ago)$/), { timeout: 2000 });
    expect(badge).not.toHaveTextContent("now ago");
    expect(badge.querySelector("svg")).toBeNull(); // a dot, no icon

    server.disconnectAll();
    await waitFor(() => expect(badge).toHaveTextContent("Reconnecting…"));
    expect(badge).toHaveAttribute("data-state", "reconnecting");
    expect(badge).toHaveClass("text-status-critical");
    expect(badge.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
    await waitFor(() => expect(badge).toHaveTextContent(/^Live/));
  });

  test("on a page with a subscription it turns amber, with a warning icon, once the last message is older than the stale limit", async () => {
    vi.useFakeTimers({ toFake: ["Date"] }); // the clock only: the socket and the badge's own timer stay real
    const { server } = installFakeLiveServer(URL);
    const socket = new LiveSocket(URL);
    render(
      <LiveSocketProvider url={URL} socket={socket}>
        <LiveBadge staleMs={10_000} />
      </LiveSocketProvider>,
    );
    socket.subscribe("fleet", {}, { onEvent: () => {} }); // the page expects data
    const badge = screen.getByRole("status", { name: "Connection" });
    await waitFor(() => expect(badge).toHaveTextContent(/^Live$/));
    server.send({ type: "heartbeat", seq: 1 });
    // The badge reads the clock once a second: move it on so the tick shows.
    vi.setSystemTime(Date.now() + 1000);
    await waitFor(() => expect(badge).toHaveTextContent("Live · updated 1 s ago"), { timeout: 2000 });

    vi.setSystemTime(Date.now() + 14_000);
    await waitFor(() => expect(badge).toHaveTextContent("Stale · updated 15 s ago"), { timeout: 2000 });
    expect(badge).toHaveAttribute("data-state", "stale");
    expect(badge).toHaveClass("text-status-warning");
    expect(badge.querySelector("svg")).toHaveAttribute("aria-hidden", "true");

    // The next message makes it fresh again.
    server.send({ type: "heartbeat", seq: 2 });
    vi.setSystemTime(Date.now() + 1000);
    await waitFor(() => expect(badge).toHaveTextContent("Live · updated 1 s ago"), { timeout: 2000 });
  });

  test("a page with no subscription expects no data, so it stays Live however old the last message", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const { server } = installFakeLiveServer(URL);
    render(
      <LiveSocketProvider url={URL} socket={new LiveSocket(URL)}>
        <LiveBadge staleMs={10_000} />
      </LiveSocketProvider>,
    );
    const badge = screen.getByRole("status", { name: "Connection" });
    await waitFor(() => expect(badge).toHaveTextContent(/^Live$/));
    server.send({ type: "heartbeat", seq: 1 });
    vi.setSystemTime(Date.now() + 30_000);
    await waitFor(() => expect(badge).toHaveTextContent("Live · updated 30 s ago"), { timeout: 2000 });
    expect(badge).toHaveAttribute("data-state", "live");
    expect(badge).toHaveClass("text-status-nominal");
  });

  test("shows connecting outside a provider", () => {
    render(<LiveBadge />);
    expect(screen.getByRole("status", { name: "Connection" })).toHaveTextContent("Connecting…");
  });
});
