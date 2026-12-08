import { LiveFeed } from "@/components/LiveFeed";
import { liveSocketUrl } from "@/lib/config";

export default function Home() {
  return (
    <main className="flex flex-1 flex-col items-center gap-6 p-8">
      <h1 className="text-3xl font-semibold tracking-tight">Drone Fleet</h1>
      <LiveFeed url={liveSocketUrl()} />
    </main>
  );
}
