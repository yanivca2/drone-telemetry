import type { DroneState } from "@/lib/api";
import { cn } from "@/lib/utils";

export type Presence = DroneState["status"];

/** A presence as a word. */
export const presenceLabel: Record<Presence, string> = { ONLINE: "Online", OFFLINE: "Offline", UNKNOWN: "Unknown" };

/**
 * A drone's presence as a dot: filled green for Online, a hollow grey ring
 * for Offline, a dashed ring for Unknown. Decorative: the text beside it
 * carries the word, so the status never rests on colour alone.
 */
export function StatusDot({ status, className }: { status: Presence; className?: string }) {
  return (
    <span
      aria-hidden="true"
      data-status={status}
      className={cn(
        "inline-block size-2 shrink-0 rounded-full",
        status === "ONLINE" && "bg-status-nominal",
        status === "OFFLINE" && "border-[1.5px] border-status-offline",
        status === "UNKNOWN" && "border border-dashed border-muted-foreground",
        className,
      )}
    />
  );
}
