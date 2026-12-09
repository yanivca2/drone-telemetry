"use client";

import { useEffect, useState } from "react";

/**
 * The version of a buffer that changes outside React, re-read once per
 * animation frame: the caller renders at most once a frame, however many
 * changes arrived in between, and not at all while nothing changed. The
 * loop stops when the component unmounts or is hidden.
 */
export function useBufferVersion(buffer: { readonly version: number }): number {
  const [version, setVersion] = useState(buffer.version);
  useEffect(() => {
    let frame = 0;
    const tick = () => {
      setVersion(buffer.version); // the same value again does not render
      frame = requestAnimationFrame(tick);
    };
    frame = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(frame);
  }, [buffer]);
  return version;
}
