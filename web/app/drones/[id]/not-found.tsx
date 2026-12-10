import Link from "next/link";

/**
 * The Drone Inspector for a drone that does not exist: a malformed ID, or
 * one no drone has reported under.
 */
export default function DroneNotFound() {
  return (
    <main className="flex flex-1 flex-col gap-4 p-4 sm:p-6">
      <h1 className="text-2xl font-semibold tracking-tight">Drone not found</h1>
      <p className="text-muted-foreground">No drone with this ID has reported to the server.</p>
      <Link href="/" className="w-fit text-sm underline underline-offset-4">
        Back to the fleet
      </Link>
    </main>
  );
}
