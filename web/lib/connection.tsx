"use client";

import { type ReactNode, createContext, useContext, useEffect, useState } from "react";

/** The state of a live socket. */
export type SocketState = "connecting" | "live" | "reconnecting";

/**
 * What the top bar's ConnectionBadge shows: the reporting view's socket
 * state, or "idle" while no view on screen holds a live socket.
 */
export type ConnectionState = SocketState | "idle";

type Connection = { state: ConnectionState; report: (state: ConnectionState) => void };

const ConnectionContext = createContext<Connection | null>(null);

/**
 * Holds the live socket's state for the app shell. Version 0's feed reports
 * it with useReportConnection; LiveSocket (E6.5) takes over that role.
 */
export function ConnectionProvider({ children }: { children: ReactNode }) {
  const [state, report] = useState<ConnectionState>("idle");
  return <ConnectionContext value={{ state, report }}>{children}</ConnectionContext>;
}

/** The current connection state; "idle" outside a ConnectionProvider. */
export function useConnectionState(): ConnectionState {
  return useContext(ConnectionContext)?.state ?? "idle";
}

/**
 * Publishes state to the enclosing ConnectionProvider, if there is one. When
 * the reporter unmounts or is hidden (Activity), its socket is closed, so the
 * state falls back to "idle" until a view reports again.
 */
export function useReportConnection(state: SocketState): void {
  const report = useContext(ConnectionContext)?.report;
  useEffect(() => {
    report?.(state);
    return () => report?.("idle");
  }, [report, state]);
}
