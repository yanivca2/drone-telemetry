"use client";

import { Moon, Sun } from "lucide-react";
import { useTheme } from "next-themes";
import { useSyncExternalStore } from "react";

import { Button } from "@/components/ui/button";

const noSubscribe = () => () => {};

/** True once hydrated: the server cannot know the stored theme, so it renders the default. */
function useHydrated(): boolean {
  return useSyncExternalStore(
    noSubscribe,
    () => true,
    () => false,
  );
}

/** Switches between the dark theme (the default) and the light one. */
export function ThemeToggle() {
  const { resolvedTheme, setTheme } = useTheme();
  const light = useHydrated() && resolvedTheme === "light";

  return (
    <Button
      variant="ghost"
      size="icon"
      aria-label="Light theme"
      aria-pressed={light}
      onClick={() => setTheme(light ? "dark" : "light")}
      className="size-11 md:size-9"
    >
      {light ? <Sun aria-hidden="true" /> : <Moon aria-hidden="true" />}
    </Button>
  );
}
