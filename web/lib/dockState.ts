"use client";

import { useSyncExternalStore } from "react";

/** Where the browser remembers whether the docked log panel is open. */
export const DOCK_KEY = "logs-dock";

const listeners = new Set<() => void>();

/** Whether the docked log panel is open: what the browser remembered, else open. */
export function readDockOpen(): boolean {
  try {
    return localStorage.getItem(DOCK_KEY) !== "closed";
  } catch {
    return true; // storage refused (private mode, quota): the default
  }
}

/** Remembers whether the docked log panel is open, and tells its readers. */
export function writeDockOpen(open: boolean): void {
  try {
    localStorage.setItem(DOCK_KEY, open ? "open" : "closed");
  } catch {
    // Not remembered; the panel still opens and closes for this page.
  }
  for (const l of listeners) l();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  window.addEventListener("storage", listener); // another tab changed it
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
}

/**
 * The docked log panel's open state, remembered across visits in
 * localStorage; open until the user closes it, so the dashboard shows the
 * live log view at once. The server renders it open (it cannot know), and
 * the browser applies what it remembered after hydrating.
 */
export function useDockOpen(): [open: boolean, setOpen: (open: boolean) => void] {
  return [useSyncExternalStore(subscribe, readDockOpen, () => true), writeDockOpen];
}
