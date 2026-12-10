"use client";

import { useSyncExternalStore } from "react";

/** The narrowest desktop width: below it, the pages use their phone layouts. */
export const DESKTOP_QUERY = "(min-width: 768px)";

/**
 * Whether the browser matches a CSS media query, following it as the window
 * changes. On the server (and before hydration) it is serverValue: desktop
 * for the layout queries, so the first paint is the one most screens keep.
 */
export function useMediaQuery(query: string, serverValue = true): boolean {
  return useSyncExternalStore(
    (onChange) => {
      const mql = window.matchMedia(query);
      mql.addEventListener("change", onChange);
      return () => mql.removeEventListener("change", onChange);
    },
    () => window.matchMedia(query).matches,
    () => serverValue,
  );
}

/** Whether the page has a desktop width (DESKTOP_QUERY). */
export function useIsDesktop(): boolean {
  return useMediaQuery(DESKTOP_QUERY);
}
