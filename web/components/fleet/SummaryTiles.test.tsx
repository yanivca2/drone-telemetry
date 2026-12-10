import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";

import { testSummary } from "@/test/msw/handlers";

import { SummaryTiles } from "./SummaryTiles";

test("summary tiles show the counts, coloured when not zero", () => {
  render(<SummaryTiles summary={{ ...testSummary, total: 1234 }} />);
  const tiles = screen.getByRole("region", { name: "Fleet summary" });
  expect(tiles).toHaveTextContent("Total1,234Online1Offline1Open alerts00 unacknowledged");
  expect(screen.getByText("1,234")).not.toHaveClass("text-status-nominal");
  expect(screen.getAllByText("1")[0]).toHaveClass("text-status-nominal");
  expect(screen.getByText("0")).not.toHaveClass("text-status-critical");
});

test("the open alerts tile shows how many are still unacknowledged", () => {
  render(<SummaryTiles summary={{ ...testSummary, open_alerts: 1200, unacknowledged_alerts: 3 }} />);
  expect(screen.getByText("1,200")).toHaveClass("text-status-critical");
  expect(screen.getByText("3 unacknowledged")).toBeInTheDocument();
});

test("summary tiles show skeletons until the counts load", () => {
  const { container } = render(<SummaryTiles summary={undefined} />);
  expect(container.querySelectorAll('[data-slot="skeleton"]')).toHaveLength(4);
  expect(screen.getAllByText("Loading")).toHaveLength(4); // for screen readers
  expect(screen.queryByText(/unacknowledged/)).not.toBeInTheDocument();
});

test("summary tiles show dashes, not skeletons, when the counts could not be loaded", () => {
  const { container } = render(<SummaryTiles summary={undefined} failed />);
  expect(screen.getAllByText("—")).toHaveLength(4);
  expect(container.querySelector('[data-slot="skeleton"]')).toBeNull();
});
