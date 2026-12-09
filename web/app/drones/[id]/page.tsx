import { Suspense, use } from "react";

import { DroneView } from "@/components/inspector/DroneView";

/** One drone: for now its presence and command panel; E10 builds the Drone Inspector around them. */
export default function DronePage({ params }: PageProps<"/drones/[id]">) {
  return (
    <main className="flex flex-1 flex-col gap-4 p-4 sm:p-6">
      <Suspense fallback={<h1 className="text-2xl font-semibold tracking-tight">Drone</h1>}>
        <Drone params={params} />
      </Suspense>
    </main>
  );
}

// The ID is only known per request, so it renders inside the Suspense boundary.
function Drone({ params }: { params: Promise<{ id: string }> }) {
  const { id } = use(params);
  return (
    <>
      <h1 className="text-2xl font-semibold tracking-tight">{id}</h1>
      <DroneView droneId={id} />
    </>
  );
}
