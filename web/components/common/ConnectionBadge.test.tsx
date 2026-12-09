import { render, screen, waitFor } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import { LiveSocketProvider } from "@/lib/liveSocket";
import { LiveSocket } from "@/lib/socket";
import { installFakeLiveServer } from "@/test/fakeLiveServer";

import { ConnectionBadge } from "./ConnectionBadge";

const URL = "ws://localhost:8080/ws";

describe("ConnectionBadge", () => {
  test("follows the socket: connecting, live, reconnecting, live", async () => {
    const { server } = installFakeLiveServer(URL);
    render(
      <LiveSocketProvider url={URL} socket={new LiveSocket(URL, { minBackoffMs: 200 })}>
        <ConnectionBadge />
      </LiveSocketProvider>,
    );
    const badge = screen.getByRole("status", { name: "Connection" });
    expect(badge).toHaveTextContent("Connecting…");
    expect(badge).toHaveClass("text-muted-foreground");
    await waitFor(() => expect(badge).toHaveTextContent("Live"));
    expect(badge).toHaveClass("text-status-nominal");
    expect(badge.querySelector("svg")).toHaveAttribute("aria-hidden", "true");

    server.disconnectAll();
    await waitFor(() => expect(badge).toHaveTextContent("Reconnecting…"));
    expect(badge).toHaveClass("text-status-warning");
    await waitFor(() => expect(badge).toHaveTextContent("Live"));
  });

  test("shows connecting outside a provider", () => {
    render(<ConnectionBadge />);
    expect(screen.getByRole("status", { name: "Connection" })).toHaveTextContent("Connecting…");
  });
});
