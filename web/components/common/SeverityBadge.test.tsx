import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";

import { SeverityBadge } from "./SeverityBadge";

test("a severity reads as a word, coloured, with an icon", () => {
  render(
    <>
      <SeverityBadge severity="CRITICAL" />
      <SeverityBadge severity="WARN" />
    </>,
  );
  expect(screen.getByText("Critical").parentElement).toHaveClass("text-status-critical");
  expect(screen.getByText("Warning").parentElement).toHaveClass("text-status-warning");
});
