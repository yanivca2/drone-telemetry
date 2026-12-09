import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";

import { testSummary } from "@/test/msw/handlers";

import { SummaryTiles } from "./SummaryTiles";

test("summary tiles show the counts, coloured when not zero", () => {
  render(<SummaryTiles summary={{ ...testSummary, total: 1234 }} />);
  const tiles = screen.getByRole("region", { name: "Fleet summary" });
  expect(tiles).toHaveTextContent("Total1,234Online1Offline1Active alerts0");
  expect(screen.getByText("1,234")).not.toHaveClass("text-status-nominal");
  expect(screen.getAllByText("1")[0]).toHaveClass("text-status-nominal");
  expect(screen.getByText("0")).not.toHaveClass("text-status-critical");
});

test("summary tiles show dashes until the counts load", () => {
  render(<SummaryTiles summary={undefined} />);
  expect(screen.getAllByText("—")).toHaveLength(4);
});
