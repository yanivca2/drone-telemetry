import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import { AppShell } from "@/components/shell/AppShell";
import { Providers } from "@/components/shell/Providers";
import { liveSocketUrl } from "@/lib/config";

import { installFakeLiveServer } from "./fakeLiveServer";

/**
 * Renders ui as the root layout does: inside the app's providers and shell,
 * with a fake live server for the app's socket. Returns the render result
 * and that server.
 */
export function renderWithShell(ui: ReactNode) {
  const { server } = installFakeLiveServer(liveSocketUrl());
  return { ...render(
    <Providers>
      <AppShell>{ui}</AppShell>
    </Providers>,
  ), live: server };
}
