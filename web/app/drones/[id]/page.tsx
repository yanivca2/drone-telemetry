import Link from "next/link";
import { Suspense, use } from "react";

/** Placeholder for the Drone Inspector, which E10 builds. */
export default function DronePage({ params }: PageProps<"/drones/[id]">) {
  return (
    <main className="flex flex-1 flex-col gap-4 p-4 sm:p-6">
      <Suspense fallback={<h1 className="text-2xl font-semibold tracking-tight">Drone</h1>}>
        <DroneName params={params} />
      </Suspense>
      <p className="text-muted-foreground">The Drone Inspector is not built yet.</p>
      <Link href="/" className="w-fit text-sm underline underline-offset-4">
        Back to the fleet
      </Link>
    </main>
  );
}

// The ID is only known per request, so it renders inside the Suspense boundary.
function DroneName({ params }: { params: Promise<{ id: string }> }) {
  const { id } = use(params);
  return <h1 className="text-2xl font-semibold tracking-tight">{id}</h1>;
}
