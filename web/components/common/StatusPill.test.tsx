import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";

import { StatusPill } from "./StatusPill";

test.each([
  ["ONLINE", "Online", "text-status-nominal"],
  ["OFFLINE", "Offline", "text-status-offline"],
  ["UNKNOWN", "Unknown", "text-muted-foreground"],
] as const)("%s shows a label and an icon in its colour", (status, label, colour) => {
  const { container } = render(<StatusPill status={status} />);
  expect(screen.getByText(label)).toBeInTheDocument();
  expect(container.firstElementChild).toHaveClass(colour);
  expect(container.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
});
