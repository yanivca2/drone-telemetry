"use client";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ThemeProvider } from "next-themes";
import { type ReactNode, useState } from "react";

import { Toaster } from "@/components/ui/sonner";
import { TooltipProvider } from "@/components/ui/tooltip";
import { liveSocketUrl } from "@/lib/config";
import { LiveSocketProvider } from "@/lib/liveSocket";

/** A query client for the app: snapshots stay fresh because the live socket keeps them so. */
export function newQueryClient(): QueryClient {
  return new QueryClient({
    // Three retries with backoff before an error shows (web dashboard design, "Server unreachable").
    defaultOptions: { queries: { staleTime: Infinity, refetchOnWindowFocus: false, retry: 3 } },
  });
}

/**
 * App-wide providers: theme (dark by default), REST cache, the live socket,
 * tooltips and toasts. Tests may pass their own query client.
 */
export function Providers({ children, client }: { children: ReactNode; client?: QueryClient }) {
  const [queryClient] = useState(() => client ?? newQueryClient());
  return (
    <ThemeProvider attribute="class" defaultTheme="dark" enableSystem={false} disableTransitionOnChange>
      <QueryClientProvider client={queryClient}>
        <LiveSocketProvider url={liveSocketUrl()}>
          <TooltipProvider>{children}</TooltipProvider>
          <Toaster />
        </LiveSocketProvider>
      </QueryClientProvider>
    </ThemeProvider>
  );
}
