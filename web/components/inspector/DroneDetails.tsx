"use client";

import { Copy } from "lucide-react";

import { Button } from "@/components/ui/button";
import type { DroneState } from "@/lib/api";
import { copyText } from "@/lib/clipboard";
import { ago } from "@/lib/time";
import { useNow } from "@/lib/useNow";

import type { ShownFrame } from "./MetricCards";

/** A boot ID shortened to its ends: "37e503a2…8e30a50a1966". */
export function shortBoot(id: string): string {
  return id.length > 20 ? `${id.slice(0, 8)}…${id.slice(-12)}` : id;
}

/**
 * The drone page's Details list on a phone, where the header has no room
 * for them: firmware, the boot ID (shortened, with a button to copy it
 * whole) and when the drone was last seen.
 */
export function DroneDetails({ firmware, frame, lastSeenAt }: { firmware: string | undefined; frame: ShownFrame | undefined; lastSeenAt: DroneState["last_seen_at"] }) {
  const now = useNow();
  return (
    <section aria-labelledby="details-heading" className="overflow-hidden rounded-xl border bg-card text-card-foreground shadow-sm">
      <h2 id="details-heading" className="px-3.5 py-3 text-sm font-semibold">
        Details
      </h2>
      <dl className="text-sm">
        <div className="flex min-h-11 items-center justify-between gap-3 border-t px-3.5">
          <dt className="text-muted-foreground">Firmware</dt>
          <dd>{firmware ?? "—"}</dd>
        </div>
        <div className="flex min-h-11 items-center justify-between gap-3 border-t pl-3.5 pr-1">
          <dt className="shrink-0 text-muted-foreground">Boot ID</dt>
          <dd className="flex min-w-0 items-center gap-0.5">
            <span className="truncate font-mono text-xs" title={frame?.boot_id}>
              {frame ? shortBoot(frame.boot_id) : "—"}
            </span>
            {frame && (
              <Button size="icon-sm" variant="ghost" aria-label="Copy boot ID" className="h-11 w-9 text-muted-foreground" onClick={() => void copyText(frame.boot_id, "Boot ID")}>
                <Copy aria-hidden="true" />
              </Button>
            )}
          </dd>
        </div>
        <div className="flex min-h-11 items-center justify-between gap-3 border-t px-3.5">
          <dt className="text-muted-foreground">Last seen</dt>
          <dd>{ago(lastSeenAt, now)}</dd>
        </div>
      </dl>
    </section>
  );
}
