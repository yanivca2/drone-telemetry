"use client";

import { ThemeProvider } from "next-themes";
import type { ReactNode } from "react";

import { Toaster } from "@/components/ui/sonner";
import { ConnectionProvider } from "@/lib/connection";

/** App-wide providers: theme (dark by default), connection state and toasts. */
export function Providers({ children }: { children: ReactNode }) {
  return (
    <ThemeProvider attribute="class" defaultTheme="dark" enableSystem={false} disableTransitionOnChange>
      <ConnectionProvider>
        {children}
        <Toaster />
      </ConnectionProvider>
    </ThemeProvider>
  );
}
