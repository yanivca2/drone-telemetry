import { act, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { toast } from "sonner";
import { describe, expect, test } from "vitest";
import { axe } from "vitest-axe";

import { renderWithShell } from "@/test/renderWithShell";

describe("AppShell", () => {
  test("puts a top bar with the product name, the search trigger, the live badge and the theme toggle above the page", () => {
    renderWithShell(<main>page content</main>);

    const bar = screen.getByRole("banner");
    expect(within(bar).getByRole("link", { name: "Drone Fleet" })).toHaveAttribute("href", "/");
    expect(within(bar).getByRole("button", { name: /^Search drones…/ })).toHaveAttribute("aria-keyshortcuts", "Meta+K Control+K");
    expect(within(bar).getByRole("button", { name: "Search drones" })).toHaveClass("md:hidden"); // the phone's icon button
    expect(within(bar).getByRole("status", { name: "Connection" })).toHaveTextContent("Connecting…");
    expect(within(bar).getByRole("button", { name: "Light theme" })).toBeInTheDocument();
    expect(screen.getByRole("main")).toHaveTextContent("page content");
    expect(bar.compareDocumentPosition(screen.getByRole("main"))).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });

  test("reaches every control by keyboard in order", async () => {
    const user = userEvent.setup();
    renderWithShell(null);

    await user.tab();
    expect(screen.getByRole("link", { name: "Drone Fleet" })).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("button", { name: /^Search drones…/ })).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("button", { name: "Search drones" })).toHaveFocus(); // hidden by CSS on a desktop, which jsdom does not apply
    await user.tab();
    expect(screen.getByRole("button", { name: "Light theme" })).toHaveFocus();
  });

  test("shows toasts", async () => {
    renderWithShell(null);
    act(() => {
      toast("Already resolved");
    });
    expect(await screen.findByText("Already resolved")).toBeInTheDocument();
  });

  test.each(["dark", "light"])("has no accessibility violations in the %s theme", async (theme) => {
    const user = userEvent.setup();
    renderWithShell(<main>page content</main>);
    if (theme === "light") await user.click(screen.getByRole("button", { name: "Light theme" }));
    expect(document.documentElement).toHaveClass(theme);

    expect(await axe(document.body)).toHaveNoViolations();
  });
});
