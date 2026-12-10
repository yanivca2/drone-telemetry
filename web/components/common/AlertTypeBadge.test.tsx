import { render, screen } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import { AlertTypeBadge } from "./AlertTypeBadge";

describe("AlertTypeBadge", () => {
  test("names the alert type, tinted by severity, with the severity for screen readers", () => {
    render(<AlertTypeBadge rule="motor_overheat" severity="CRITICAL" />);
    const badge = screen.getByText(/Overheat/);
    expect(badge).toHaveAttribute("data-severity", "CRITICAL");
    expect(badge).toHaveClass("text-status-critical");
    expect(badge).toHaveTextContent("Overheat, critical");
  });

  test("counts the drone's other open alerts", () => {
    render(<AlertTypeBadge rule="low_battery" severity="WARN" more={2} />);
    const badge = screen.getByText(/Low battery/);
    expect(badge).toHaveClass("text-status-warning");
    expect(badge).toHaveTextContent("Low battery+2, warning");
  });

  test("without a rule, the severity is the label", () => {
    render(<AlertTypeBadge severity="CRITICAL" />);
    expect(screen.getByText("Critical")).toHaveAttribute("data-severity", "CRITICAL");
  });
});
