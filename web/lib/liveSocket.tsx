"use client";

import { type ReactNode, createContext, useContext, useEffect, useRef, useState, useSyncExternalStore } from "react";

import { LiveSocket, type SocketState, type StreamFilter, type StreamHandlers, type StreamName } from "./socket";

const LiveSocketContext = createContext<LiveSocket | null>(null);

/**
 * Owns the app's one LiveSocket: connected while mounted (and while its page
 * is shown), closed when unmounted. A test can pass its own socket.
 */
export function LiveSocketProvider({ url, socket, children }: { url: string; socket?: LiveSocket; children: ReactNode }) {
  const [live] = useState(() => socket ?? new LiveSocket(url));
  useEffect(() => {
    live.start();
    return () => live.stop();
  }, [live]);
  return <LiveSocketContext value={live}>{children}</LiveSocketContext>;
}

/** The app's LiveSocket. */
export function useLiveSocket(): LiveSocket {
  const live = useContext(LiveSocketContext);
  if (!live) throw new Error("useLiveSocket needs a LiveSocketProvider");
  return live;
}

const noSubscribe = () => () => {};

/** The socket's state; "connecting" outside a LiveSocketProvider and on the server. */
export function useConnectionState(): SocketState {
  const live = useContext(LiveSocketContext);
  return useSyncExternalStore(
    live?.onState ?? noSubscribe,
    () => live?.state ?? "connecting",
    () => "connecting",
  );
}

/**
 * Subscribes to stream with filter while the calling component is mounted
 * and shown: hidden pages (Activity) run their effects' cleanup, which ends
 * the subscription, and subscribe again when shown. handlers may change on
 * every render without resubscribing; a new filter resubscribes.
 */
export function useLiveStream(stream: StreamName, filter: StreamFilter | undefined, handlers: StreamHandlers): void {
  const live = useLiveSocket();
  const latest = useRef(handlers);
  useEffect(() => {
    latest.current = handlers;
  });
  const filterKey = JSON.stringify(filter ?? {});
  useEffect(
    () =>
      live.subscribe(stream, JSON.parse(filterKey) as StreamFilter, {
        onEvent: (data) => latest.current.onEvent(data),
        onSkipped: (count) => latest.current.onSkipped?.(count),
        onResync: () => latest.current.onResync?.(),
      }),
    [live, stream, filterKey],
  );
}
