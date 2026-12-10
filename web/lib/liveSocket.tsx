"use client";

import { type ReactNode, createContext, useContext, useEffect, useRef, useState, useSyncExternalStore } from "react";

import { LiveSocket, type SocketState, type StreamError, type StreamFilter, type StreamHandlers, type StreamName } from "./socket";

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
 * Client time of the socket's last message from the server (heartbeats
 * included), read as of this render; undefined before the first message and
 * outside a LiveSocketProvider. Pair it with useNow to keep it current.
 */
export function useLastMessageAt(): number | undefined {
  return useContext(LiveSocketContext)?.lastMessageAt;
}

/** How many stream subscriptions the page holds, as of this render; 0 outside a LiveSocketProvider. */
export function useSubscriptionCount(): number {
  return useContext(LiveSocketContext)?.subscriptions ?? 0;
}

/**
 * Subscribes to stream with filter while the calling component is mounted
 * and shown: hidden pages (Activity) run their effects' cleanup, which ends
 * the subscription, and subscribe again when shown. handlers may change on
 * every render without resubscribing; a new filter resubscribes. Returns
 * the server's refusal of the subscription, if it refused it: the stream is
 * not tried again until the stream or filter changes.
 */
export function useLiveStream(
  stream: StreamName,
  filter: StreamFilter | undefined,
  handlers: StreamHandlers,
): { error: StreamError | null } {
  const live = useLiveSocket();
  const latest = useRef(handlers);
  useEffect(() => {
    latest.current = handlers;
  });
  const filterKey = JSON.stringify(filter ?? {});
  const key = `${stream} ${filterKey}`;
  // A refusal belongs to the subscription it refused: one for another
  // stream or filter is no longer shown.
  const [refusal, setRefusal] = useState<{ key: string; error: StreamError } | null>(null);
  useEffect(() => {
    const stop = live.subscribe(stream, JSON.parse(filterKey) as StreamFilter, {
      onEvent: (data) => latest.current.onEvent(data),
      onSkipped: (count) => latest.current.onSkipped?.(count),
      onResync: (reason) => latest.current.onResync?.(reason),
      onError: (error) => {
        setRefusal({ key: `${stream} ${filterKey}`, error });
        latest.current.onError?.(error);
      },
    });
    return () => {
      stop();
      // A refusal belongs to this subscription; the next one starts clean.
      setRefusal(null);
    };
  }, [live, stream, filterKey]);
  return { error: refusal?.key === key ? refusal.error : null };
}
