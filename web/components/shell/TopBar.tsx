import { LoaderCircle, Plane } from "lucide-react";
import Link from "next/link";
import { Suspense } from "react";

import { LiveBadge } from "@/components/common/LiveBadge";
import { Badge } from "@/components/ui/badge";

import { CommandMenu } from "./CommandMenu";
import { HealthBanner } from "./HealthBanner";
import { ThemeToggle } from "./ThemeToggle";

/**
 * The app shell's top bar: product name, the ⌘K drone search, the live
 * badge and the theme toggle, with the health banner under them, so it
 * stays in view however far the page is scrolled. On phones the search is
 * an icon button and every button is 44 px.
 */
export function TopBar() {
  return (
    <header className="sticky top-0 z-10 border-b bg-background/95 backdrop-blur supports-backdrop-filter:bg-background/80">
      <div className="mx-auto flex h-14 max-w-screen-2xl items-center gap-1 pr-1.5 pl-4 md:gap-4 md:px-6">
        <Link href="/" className="flex flex-1 items-center gap-2 rounded-md text-[15px] font-semibold tracking-tight focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none">
          <Plane aria-hidden="true" className="size-[18px]" />
          Drone Fleet
        </Link>
        <CommandMenu />
        {/* The badge reads the clock, which the server's render cannot: it renders in the browser, behind its connecting state. */}
        <Suspense
          fallback={
            <Badge role="status" aria-label="Connection" variant="outline" className="h-7 gap-1.5 rounded-md text-muted-foreground">
              <LoaderCircle aria-hidden="true" className="animate-spin" />
              Connecting…
            </Badge>
          }
        >
          <LiveBadge />
        </Suspense>
        <ThemeToggle />
      </div>
      <HealthBanner />
    </header>
  );
}
