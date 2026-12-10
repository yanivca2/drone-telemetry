import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, test, vi } from "vitest";
import { axe } from "vitest-axe";

import { KpiFilterCard } from "./KpiFilterCard";

describe("KpiFilterCard", () => {
  test("is a button that applies its filter, pressed with a ring and a Filtering tag", async () => {
    const onClick = vi.fn();
    const { rerender } = render(<KpiFilterCard label="Open alerts" value="36" tone="critical" aside="34 critical · 2 warning" footer={<span>12 unacknowledged</span>} pressed={false} onClick={onClick} />);
    const card = screen.getByRole("button", { name: /Open alerts/ });
    expect(card).toHaveAttribute("aria-pressed", "false");
    expect(card).toHaveTextContent("Open alerts3634 critical · 2 warning12 unacknowledged");
    expect(screen.getByText("36")).toHaveClass("text-status-critical");
    expect(screen.queryByText("Filtering")).not.toBeInTheDocument();
    await userEvent.click(card);
    expect(onClick).toHaveBeenCalledOnce();

    rerender(<KpiFilterCard label="Open alerts" value="36" pressed onClick={onClick} />);
    expect(card).toHaveAttribute("aria-pressed", "true");
    expect(card).toHaveClass("ring-1");
    expect(screen.getByText("Filtering")).toBeInTheDocument();
    expect(screen.getByText("36")).not.toHaveClass("text-status-critical");
    expect(await axe(document.body)).toHaveNoViolations();
  });

  test("pulses while the count loads, and shows a dash when it could not be loaded", () => {
    const { container, rerender } = render(<KpiFilterCard label="Online" value={undefined} loading pressed={false} onClick={() => {}} />);
    expect(container.querySelector('[data-slot="skeleton"]')).not.toBeNull();
    expect(screen.getByText("Loading")).toHaveClass("sr-only");
    rerender(<KpiFilterCard label="Online" value={undefined} pressed={false} onClick={() => {}} />);
    expect(container.querySelector('[data-slot="skeleton"]')).toBeNull();
    expect(screen.getByText("—")).toBeInTheDocument();
  });
});
