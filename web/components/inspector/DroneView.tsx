"use client";

import Link from "next/link";

import { StatusPill } from "@/components/common/StatusPill";
import { Button } from "@/components/ui/button";
import { ApiError } from "@/lib/api";
import { useDroneState } from "@/lib/useDrone";

import { CommandPanel } from "./CommandPanel";

/**
 * The drone page until the Drone Inspector (E10): the drone's presence and
 * its command panel. An unknown drone gets a not-found message with a way
 * back to the fleet.
 */
export function DroneView({ droneId }: { droneId: string }) {
  const drone = useDroneState(droneId);
  const back = (
    <Link href="/" className="w-fit text-sm underline underline-offset-4">
      Back to the fleet
    </Link>
  );
  if (drone.error instanceof ApiError && drone.error.status === 404) {
    return (
      <>
        <p role="alert" className="text-muted-foreground">
          No drone {droneId} has reported.
        </p>
        {back}
      </>
    );
  }
  return (
    <>
      <div className="flex items-center gap-2 text-sm" aria-live="polite">
        {drone.data ? (
          <StatusPill status={drone.data.status} />
        ) : drone.error ? (
          <span role="alert" className="flex items-center gap-2 text-status-critical">
            Could not load the drone: {drone.error.message}
            <Button size="sm" variant="outline" onClick={() => void drone.refetch()}>
              Retry
            </Button>
          </span>
        ) : (
          <span className="text-muted-foreground">Loading…</span>
        )}
      </div>
      <CommandPanel droneId={droneId} status={drone.data?.status} />
      {back}
    </>
  );
}
