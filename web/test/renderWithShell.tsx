import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import { AppShell } from "@/components/shell/AppShell";
import { Providers } from "@/components/shell/Providers";

/** Renders ui as the root layout does: inside the app's providers and shell. */
export function renderWithShell(ui: ReactNode) {
  return render(
    <Providers>
      <AppShell>{ui}</AppShell>
    </Providers>,
  );
}
