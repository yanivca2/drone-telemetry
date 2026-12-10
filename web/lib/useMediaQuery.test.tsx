import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";

import { setViewportWidth } from "@/test/viewport";

import { useIsDesktop, useMediaQuery } from "./useMediaQuery";

function Width() {
  const desktop = useIsDesktop();
  const wide = useMediaQuery("(min-width: 1200px)");
  return <p>{`${desktop ? "desktop" : "phone"} ${wide ? "wide" : "narrow"}`}</p>;
}

test("follows the window's width as it changes", () => {
  render(<Width />);
  expect(screen.getByText("desktop narrow")).toBeInTheDocument();
  setViewportWidth(390);
  expect(screen.getByText("phone narrow")).toBeInTheDocument();
  setViewportWidth(1440);
  expect(screen.getByText("desktop wide")).toBeInTheDocument();
});

test("renders the desktop layout on the server, which has no window", async () => {
  const { renderToString } = await import("react-dom/server");
  expect(renderToString(<Width />)).toContain("desktop wide");
});
