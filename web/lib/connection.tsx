"use client";

import { type ReactNode, createContext, useContext, useEffect, useState } from "react";

/** The live socket's state, as the top bar's ConnectionBadge shows it. */
export type ConnectionState = "connecting" | "live" | "reconnecting";

type Connection = { state: ConnectionState; report: (state: ConnectionState) => void };

const ConnectionContext = createContext<Connection | null>(null);

/**
 * Holds the live socket's state for the app shell. Version 0's feed reports
 * it with useReportConnection; LiveSocket (E6.5) takes over that role.
 */
export function ConnectionProvider({ children }: { children: ReactNode }) {
  const [state, report] = useState<ConnectionState>("connecting");
  return <ConnectionContext value={{ state, report }}>{children}</ConnectionContext>;
}

/** The current connection state; "connecting" outside a ConnectionProvider. */
export function useConnectionState(): ConnectionState {
  return useContext(ConnectionContext)?.state ?? "connecting";
}

/**
 * Publishes state to the enclosing ConnectionProvider, if there is one. When
 * the reporter unmounts or is hidden (Activity), its socket is closed, so the
 * state falls back to "connecting" until it reports again.
 */
export function useReportConnection(state: ConnectionState): void {
  const report = useContext(ConnectionContext)?.report;
  useEffect(() => {
    report?.(state);
    return () => report?.("connecting");
  }, [report, state]);
}
