import { render } from "@testing-library/react";
import { expect, test } from "vitest";

import { StatusDot, presenceLabel } from "./StatusDot";

test.each([
  ["ONLINE", "bg-status-nominal", "Online"],
  ["OFFLINE", "border-status-offline", "Offline"],
  ["UNKNOWN", "border-dashed", "Unknown"],
] as const)("%s is a decorative dot in its style, with a word to go beside it", (status, style, word) => {
  const { container } = render(<StatusDot status={status} />);
  const dot = container.firstElementChild!;
  expect(dot).toHaveAttribute("aria-hidden", "true");
  expect(dot).toHaveAttribute("data-status", status);
  expect(dot).toHaveClass(style);
  expect(presenceLabel[status]).toBe(word);
});
