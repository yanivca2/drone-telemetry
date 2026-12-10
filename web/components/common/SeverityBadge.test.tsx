import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";

import { SeverityBadge } from "./SeverityBadge";

test("a severity reads as a word, tinted, with an icon", () => {
  render(
    <>
      <SeverityBadge severity="CRITICAL" />
      <SeverityBadge severity="WARN" />
    </>,
  );
  expect(screen.getByText("Critical")).toHaveClass("text-status-critical");
  expect(screen.getByText("Warning")).toHaveClass("text-status-warning");
  expect(screen.getByText("Critical").querySelector("svg")).toHaveAttribute("aria-hidden", "true");
});
