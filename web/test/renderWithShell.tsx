import type { QueryClient } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import { AppShell } from "@/components/shell/AppShell";
import { Providers } from "@/components/shell/Providers";
import { liveSocketUrl } from "@/lib/config";

import { installFakeLiveServer } from "./fakeLiveServer";

function inShell(ui: ReactNode, client?: QueryClient) {
  return (
    <Providers client={client}>
      <AppShell>{ui}</AppShell>
    </Providers>
  );
}

/**
 * Renders ui as the root layout does: inside the app's providers and shell,
 * with a fake live server for the app's socket. Returns the render result,
 * whose rerender keeps the shell, and that server. A test may pass its own
 * query client, for example one that does not retry.
 */
export function renderWithShell(ui: ReactNode, client?: QueryClient) {
  const { server } = installFakeLiveServer(liveSocketUrl());
  const result = render(inShell(ui, client));
  return { ...result, rerender: (next: ReactNode) => result.rerender(inShell(next, client)), live: server };
}
