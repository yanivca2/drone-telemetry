import { render, screen } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import { BatteryBar, batteryTone } from "./BatteryBar";

describe("BatteryBar", () => {
  test("a bar in the level's tone, with the rounded number beside it", () => {
    render(<BatteryBar pct={63.4} />);
    const bar = screen.getByRole("progressbar", { name: "Battery" });
    expect(bar).toHaveAttribute("aria-valuenow", "63.4");
    expect(bar).toHaveClass("[&>[data-slot=progress-indicator]]:bg-status-nominal");
    expect(screen.getByText("63")).toBeInTheDocument();
  });

  test("the tone follows the level: nominal from 50 %, a warning from 20 %, critical below", () => {
    expect([batteryTone(50), batteryTone(49.9), batteryTone(20), batteryTone(19.9)]).toEqual(["nominal", "warning", "warning", "critical"]);
    const { rerender } = render(<BatteryBar pct={30} value="percent" />);
    expect(screen.getByRole("progressbar")).toHaveClass("[&>[data-slot=progress-indicator]]:bg-status-warning");
    expect(screen.getByText("30%")).not.toHaveClass("text-status-critical");
    rerender(<BatteryBar pct={14} value="percent" size="sm" />);
    expect(screen.getByRole("progressbar")).toHaveClass("[&>[data-slot=progress-indicator]]:bg-status-critical", "w-9");
    expect(screen.getByText("14%")).toHaveClass("text-status-critical", "font-semibold");
  });

  test("the bar alone, as wide as its container, where a card shows the value itself", () => {
    render(<BatteryBar pct={120} value="none" size="full" />);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "100"); // clamped
    expect(screen.getByRole("progressbar")).toHaveClass("w-full");
    expect(screen.queryByText(/\d/)).not.toBeInTheDocument();
  });

  test("a dash without a level", () => {
    render(<BatteryBar pct={undefined} />);
    expect(screen.getByText("—")).toHaveClass("text-muted-foreground");
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
  });
});
