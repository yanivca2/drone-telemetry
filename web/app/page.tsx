import { Suspense } from "react";

import { FleetDashboard } from "@/components/fleet/FleetDashboard";

export default function Home() {
  return (
    <main className="flex flex-1 flex-col gap-6 p-4 sm:p-6">
      <h1 className="text-2xl font-semibold tracking-tight">Fleet Dashboard</h1>
      {/* The dashboard reads its filters from the URL. */}
      <Suspense fallback={<p className="text-sm text-muted-foreground">Loading…</p>}>
        <FleetDashboard />
      </Suspense>
    </main>
  );
}
