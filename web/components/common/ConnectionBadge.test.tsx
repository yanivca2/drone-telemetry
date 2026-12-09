import { act, render, screen } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import { ConnectionProvider, type SocketState, useReportConnection } from "@/lib/connection";

import { ConnectionBadge } from "./ConnectionBadge";

function Reporter({ state }: { state: SocketState }) {
  useReportConnection(state);
  return null;
}

describe("ConnectionBadge", () => {
  test.each([
    ["connecting", "Connecting…", "text-muted-foreground"],
    ["live", "Live", "text-status-nominal"],
    ["reconnecting", "Reconnecting…", "text-status-warning"],
  ] as const)("shows %s with a label, an icon and its colour", (state, label, colour) => {
    render(
      <ConnectionProvider>
        <Reporter state={state} />
        <ConnectionBadge />
      </ConnectionProvider>,
    );

    const badge = screen.getByRole("status", { name: "Connection" });
    expect(badge).toHaveTextContent(label);
    expect(badge).toHaveClass(colour);
    expect(badge.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
  });

  test("says it is not live while no view reports a socket", () => {
    render(
      <ConnectionProvider>
        <ConnectionBadge />
      </ConnectionProvider>,
    );
    const badge = screen.getByRole("status", { name: "Connection" });
    expect(badge).toHaveTextContent("Not live");
    expect(badge).toHaveClass("text-muted-foreground");
    expect(badge.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
  });

  test("follows the reported state, and goes back to not live when the reporter goes away", () => {
    const view = (state: SocketState | null) => (
      <ConnectionProvider>
        {state && <Reporter state={state} />}
        <ConnectionBadge />
      </ConnectionProvider>
    );
    const { rerender } = render(view("live"));
    const badge = screen.getByRole("status", { name: "Connection" });
    expect(badge).toHaveTextContent("Live");

    rerender(view("reconnecting"));
    expect(badge).toHaveTextContent("Reconnecting…");

    rerender(view(null));
    expect(badge).toHaveTextContent("Not live");
  });

  test("is not live outside a ConnectionProvider, and reporting there is harmless", () => {
    render(
      <>
        <Reporter state="live" />
        <ConnectionBadge />
      </>,
    );
    act(() => {});
    expect(screen.getByRole("status", { name: "Connection" })).toHaveTextContent("Not live");
  });
});
