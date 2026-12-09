import { LiveFeed } from "@/components/LiveFeed";
import { liveSocketUrl } from "@/lib/config";

export default function Home() {
  return (
    <main className="flex flex-1 flex-col gap-6 p-4 sm:p-6">
      <h1 className="text-2xl font-semibold tracking-tight">Fleet Dashboard</h1>
      <LiveFeed url={liveSocketUrl()} />
    </main>
  );
}
