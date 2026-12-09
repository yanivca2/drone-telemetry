import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, test } from "vitest";

import { renderWithShell } from "@/test/renderWithShell";

const html = document.documentElement;

describe("ThemeToggle", () => {
  test("starts dark, switches to light and back, and remembers the choice", async () => {
    const user = userEvent.setup();
    renderWithShell(null);

    const toggle = screen.getByRole("button", { name: "Light theme" });
    expect(html).toHaveClass("dark");
    expect(toggle).toHaveAttribute("aria-pressed", "false");

    await user.click(toggle);
    expect(html).toHaveClass("light");
    expect(html).not.toHaveClass("dark");
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    expect(localStorage.getItem("theme")).toBe("light");

    await user.click(toggle);
    expect(html).toHaveClass("dark");
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(localStorage.getItem("theme")).toBe("dark");
  });

  test("starts from a stored light choice", () => {
    localStorage.setItem("theme", "light");
    renderWithShell(null);

    expect(html).toHaveClass("light");
    expect(screen.getByRole("button", { name: "Light theme" })).toHaveAttribute("aria-pressed", "true");
  });
});

test("renders the dark default on the server, which cannot know the stored theme", async () => {
  const { renderToString } = await import("react-dom/server");
  const { ThemeProvider } = await import("next-themes");
  const { ThemeToggle } = await import("./ThemeToggle");
  localStorage.setItem("theme", "light");

  const markup = renderToString(
    <ThemeProvider attribute="class" defaultTheme="dark" enableSystem={false}>
      <ThemeToggle />
    </ThemeProvider>,
  );
  expect(markup).toContain('aria-pressed="false"');
});
