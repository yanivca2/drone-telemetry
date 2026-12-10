"use client";

import { TriangleAlert } from "lucide-react";
import { useState } from "react";

import { useDataMayBeDelayed } from "@/lib/useServerHealth";

/**
 * A thin banner in the top bar while the server reports degraded health
 * (web dashboard design, "Loading, error and reconnect states"). The live
 * region is always there, so screen readers announce the banner when it
 * appears, and, once it has been shown, that live data is up to date again
 * when it clears.
 */
export function HealthBanner() {
  const delayed = useDataMayBeDelayed();
  const [wasDelayed, setWasDelayed] = useState(false);
  if (delayed && !wasDelayed) setWasDelayed(true);
  return (
    <div role="status" aria-label="Server health">
      {delayed ? (
        <p className="flex items-center justify-center gap-2 border-t border-status-warning/40 bg-status-warning/10 px-4 py-1 text-sm">
          <TriangleAlert aria-hidden="true" className="size-4 text-status-warning" />
          Live data may be delayed
        </p>
      ) : (
        wasDelayed && <span className="sr-only">Live data is up to date</span>
      )}
    </div>
  );
}
