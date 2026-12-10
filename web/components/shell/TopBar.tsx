import { Plane } from "lucide-react";
import Link from "next/link";

import { ConnectionBadge } from "@/components/common/ConnectionBadge";

import { DroneSearch } from "./DroneSearch";
import { HealthBanner } from "./HealthBanner";
import { ThemeToggle } from "./ThemeToggle";

/**
 * The app shell's top bar: product name, drone ID search, connection state
 * and theme toggle, with the health banner under them, so it stays in view
 * however far the page is scrolled.
 */
export function TopBar() {
  return (
    <header className="sticky top-0 z-10 border-b bg-background/95 backdrop-blur supports-backdrop-filter:bg-background/80">
      <div className="mx-auto flex max-w-screen-2xl flex-wrap items-center gap-x-4 gap-y-2 px-4 py-2 sm:flex-nowrap sm:px-6">
        <Link href="/" className="flex items-center gap-2 rounded-md font-semibold tracking-tight focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none">
          <Plane aria-hidden="true" className="size-5" />
          Drone Fleet
        </Link>
        {/* On phones the search takes its own row below; the tab order stays name, search, controls. */}
        <div className="order-last w-full sm:order-none sm:ml-auto sm:w-auto">
          <DroneSearch />
        </div>
        <div className="ml-auto flex items-center gap-2 sm:ml-0">
          <ConnectionBadge />
          <ThemeToggle />
        </div>
      </div>
      <HealthBanner />
    </header>
  );
}
