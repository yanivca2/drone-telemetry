import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import { AppShell } from "@/components/shell/AppShell";
import { Providers } from "@/components/shell/Providers";
import { liveSocketUrl } from "@/lib/config";

import { installFakeLiveServer } from "./fakeLiveServer";

function inShell(ui: ReactNode) {
  return (
    <Providers>
      <AppShell>{ui}</AppShell>
    </Providers>
  );
}

/**
 * Renders ui as the root layout does: inside the app's providers and shell,
 * with a fake live server for the app's socket. Returns the render result,
 * whose rerender keeps the shell, and that server.
 */
export function renderWithShell(ui: ReactNode) {
  const { server } = installFakeLiveServer(liveSocketUrl());
  const result = render(inShell(ui));
  return { ...result, rerender: (next: ReactNode) => result.rerender(inShell(next)), live: server };
}
