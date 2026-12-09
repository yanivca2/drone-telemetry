"use client";

import { useEffect, useRef, useState } from "react";

/** How long a search box waits after the last keystroke before it updates the URL. */
export const SEARCH_DEBOUNCE_MS = 250;

/**
 * A search box's text that lives here while it is typed, so no keystroke
 * waits for the URL, and goes to commit once typing pauses for delay ms.
 * value is the text in the URL: a change of it from elsewhere (back, forward,
 * a link) replaces the text unless a commit of ours is still pending.
 */
export function useDebouncedText(value: string, commit: (text: string) => void, delay = SEARCH_DEBOUNCE_MS): [string, (text: string) => void] {
  const [text, setText] = useState(value);
  const [seen, setSeen] = useState(value);
  const pending = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const latest = useRef(commit);
  useEffect(() => {
    latest.current = commit;
  });
  if (value !== seen) {
    setSeen(value);
    if (pending.current === undefined) setText(value);
  }
  useEffect(() => () => clearTimeout(pending.current), []);
  const type = (next: string) => {
    setText(next);
    clearTimeout(pending.current);
    pending.current = setTimeout(() => {
      pending.current = undefined;
      latest.current(next);
    }, delay);
  };
  return [text, type];
}
