import { render, screen } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import { ThresholdValue } from "./ThresholdValue";

const t = { critical: { op: ">" as const, value: 85 }, warning: { op: ">" as const, value: 70 } };

describe("ThresholdValue", () => {
  test("a value above the hard limit is red, bold, marked ▲ and read as critical", () => {
    const { container } = render(<ThresholdValue value={93.33} thresholds={t} />);
    const el = container.firstElementChild!;
    expect(el).toHaveAttribute("data-breach", "critical");
    expect(el).toHaveClass("text-status-critical", "font-semibold", "tabular-nums");
    expect(el).toHaveTextContent("▲ critical, 93.3");
    expect(screen.getByText("▲")).toHaveAttribute("aria-hidden", "true");
    expect(screen.getByText("critical,")).toHaveClass("sr-only");
  });

  test("a value in the soft band is amber, with the unit where asked", () => {
    const { container } = render(<ThresholdValue value={74.2} thresholds={t} unit=" °C" />);
    const el = container.firstElementChild!;
    expect(el).toHaveAttribute("data-breach", "warning");
    expect(el).toHaveClass("text-status-warning");
    expect(el).toHaveTextContent("warning, 74.2 °C");
    expect(el.textContent).not.toContain("▲");
  });

  test("a nominal value is plain; a missing one a dash", () => {
    const { container, rerender } = render(<ThresholdValue value={31.5} thresholds={t} digits={0} />);
    expect(container.firstElementChild).not.toHaveAttribute("data-breach");
    expect(container.firstElementChild).toHaveTextContent(/^32$/);
    rerender(<ThresholdValue value={undefined} thresholds={t} />);
    expect(screen.getByText("—")).toHaveClass("text-muted-foreground");
  });

  test("without rules nothing is marked", () => {
    const { container } = render(<ThresholdValue value={99} thresholds={{}} />);
    expect(container.firstElementChild).not.toHaveAttribute("data-breach");
  });
});
