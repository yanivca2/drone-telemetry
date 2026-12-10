"use client";

import { LoaderCircle, RefreshCw, TriangleAlert } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { LIVE_STALE_MS } from "@/lib/config";
import { useConnectionState, useLastMessageAt, useSubscriptionCount } from "@/lib/liveSocket";
import { agoShort } from "@/lib/time";
import { useNow } from "@/lib/useNow";
import { cn } from "@/lib/utils";

/**
 * Whether the page's data is live: green while the socket is live and a
 * message came within staleMs (heartbeats included), amber once the data is
 * older than that, red while reconnecting; with when the last message came.
 * A page that subscribes to no stream expects no data, so it is never
 * stale: it shows Live however long ago the last message came. Each state
 * has its own icon and word, so it never rests on colour alone. On phones
 * the words around the age are hidden.
 */
export function LiveBadge({ staleMs = LIVE_STALE_MS }: { staleMs?: number }) {
  const state = useConnectionState();
  const last = useLastMessageAt();
  const subscribed = useSubscriptionCount() > 0;
  const now = useNow();
  const stale = state === "live" && subscribed && last !== undefined && now - last > staleMs;
  const shown = stale ? "stale" : state;
  const age = last === undefined ? undefined : agoShort(new Date(last).toISOString(), now);
  return (
    <Badge
      role="status"
      aria-label="Connection"
      variant="outline"
      data-state={shown}
      className={cn(
        "h-7 gap-1.5 rounded-md",
        shown === "connecting" && "text-muted-foreground",
        shown === "live" && "border-status-nominal/40 bg-status-nominal/10 text-status-nominal",
        shown === "stale" && "border-status-warning/40 bg-status-warning/10 text-status-warning",
        shown === "reconnecting" && "border-status-critical/40 bg-status-critical/10 text-status-critical",
      )}
    >
      {shown === "connecting" && <LoaderCircle aria-hidden="true" className="animate-spin" />}
      {shown === "live" && <span aria-hidden="true" className="size-[7px] rounded-full bg-current" />}
      {shown === "stale" && <TriangleAlert aria-hidden="true" />}
      {shown === "reconnecting" && <RefreshCw aria-hidden="true" />}
      {shown === "connecting" && "Connecting…"}
      {shown === "reconnecting" && "Reconnecting…"}
      {(shown === "live" || shown === "stale") && (
        <span>
          {shown === "live" ? "Live" : "Stale"}
          {age !== undefined && (
            <>
              {" · "}
              <span className="hidden md:inline">updated </span>
              {age === "now" ? (
                <>
                  <span className="hidden md:inline">just </span>now
                </>
              ) : (
                <>
                  {age}
                  <span className="hidden md:inline"> ago</span>
                </>
              )}
            </>
          )}
        </span>
      )}
    </Badge>
  );
}
