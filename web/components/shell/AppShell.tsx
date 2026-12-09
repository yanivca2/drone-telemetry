import type { ReactNode } from "react";

import { TopBar } from "./TopBar";

/** The top bar above the page content. */
export function AppShell({ children }: { children: ReactNode }) {
  return (
    <>
      <TopBar />
      <div className="mx-auto flex w-full max-w-screen-2xl flex-1 flex-col">{children}</div>
    </>
  );
}
