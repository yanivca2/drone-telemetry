import { StatusPill } from "@/components/common/StatusPill";
import type { DroneState } from "@/lib/api";
import { ago } from "@/lib/time";
import { useNow } from "@/lib/useNow";

import { type ShownFrame, formatLocation } from "./MetricCards";

/**
 * The Drone Inspector's header facts: presence, last seen, firmware, the
 * current location and the boot the latest frame came from. Location and
 * boot follow the drone's current and stale frames, never late ones.
 */
export function DroneHeader({
  drone,
  firmware,
  frame,
}: {
  drone: DroneState;
  firmware: string | undefined;
  frame: ShownFrame | undefined;
}) {
  return (
    <div role="group" aria-label="Drone">
      <dl className="flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
        <Fact term="Status">
          {/* Only presence is announced: the rest changes every second. */}
          <span aria-live="polite">
            <StatusPill status={drone.status} />
          </span>
        </Fact>
        <Fact term="Last seen">
          <LastSeen at={drone.last_seen_at} />
        </Fact>
        <Fact term="Firmware">{firmware ?? "—"}</Fact>
        <Fact term="Location">{frame ? formatLocation(frame) : "—"}</Fact>
        <Fact term="Boot">
          <span className="font-mono text-xs">{frame?.boot_id ?? "—"}</span>
        </Fact>
      </dl>
    </div>
  );
}

function Fact({ term, children }: { term: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center gap-2">
      <dt className="text-muted-foreground">{term}</dt>
      <dd className="tabular-nums">{children}</dd>
    </div>
  );
}

/** How long ago the drone was last heard from, ticking each second on its own. */
function LastSeen({ at }: { at: string | undefined }) {
  const now = useNow();
  return <time dateTime={at}>{ago(at, now)}</time>;
}
