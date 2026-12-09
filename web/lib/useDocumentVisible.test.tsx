import { act, render, screen } from "@testing-library/react";
import { renderToString } from "react-dom/server";
import { describe, expect, test, vi } from "vitest";

import { useDocumentVisible } from "./useDocumentVisible";

function Probe() {
  return <p>{useDocumentVisible() ? "shown" : "hidden"}</p>;
}

describe("useDocumentVisible", () => {
  test("follows the tab's visibility", () => {
    let state: DocumentVisibilityState = "visible";
    vi.spyOn(document, "visibilityState", "get").mockImplementation(() => state);
    render(<Probe />);
    expect(screen.getByText("shown")).toBeInTheDocument();
    state = "hidden";
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(screen.getByText("hidden")).toBeInTheDocument();
  });

  test("is shown when rendered on the server", () => {
    expect(renderToString(<Probe />)).toContain("shown");
  });
});
