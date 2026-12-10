import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { Suspense, use } from "react";

import { DroneView } from "@/components/inspector/DroneView";
import { isDroneId } from "@/lib/droneId";

/** The tab names the drone. */
export async function generateMetadata({ params }: PageProps<"/drones/[id]">): Promise<Metadata> {
  const { id } = await params;
  return { title: isDroneId(id) ? id : "Drone not found" };
}

/** The Drone Inspector: one drone in depth. An unknown ID gets the not-found page. */
export default function DronePage({ params }: PageProps<"/drones/[id]">) {
  return (
    <main className="flex flex-1 flex-col gap-6 p-4 sm:p-6">
      <Suspense fallback={<h1 className="text-2xl font-semibold tracking-tight">Drone</h1>}>
        <Drone params={params} />
      </Suspense>
    </main>
  );
}

// The ID is only known per request, so it renders inside the Suspense boundary.
function Drone({ params }: { params: Promise<{ id: string }> }) {
  const { id } = use(params);
  // A malformed ID names no drone: the not-found page, without asking the server.
  if (!isDroneId(id)) notFound();
  return (
    <>
      <h1 className="text-2xl font-semibold tracking-tight">{id}</h1>
      <DroneView droneId={id} />
    </>
  );
}
