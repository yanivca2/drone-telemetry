import { screen, waitFor } from "@testing-library/react";
import { http, HttpResponse, type JsonBodyType } from "msw";
import { describe, expect, test } from "vitest";
import { axe } from "vitest-axe";

import { newQueryClient } from "@/components/shell/Providers";
import { API_URL, HEALTH_POLL_MS } from "@/lib/config";
import { healthKey } from "@/lib/useServerHealth";
import { server as msw } from "@/test/msw/server";
import { renderWithShell } from "@/test/renderWithShell";

const region = () => screen.getByRole("status", { name: "Server health" });
const DELAYED = "Live data may be delayed";

/** Serves /readyz with whatever answer holds when it is asked; status 0 is no answer at all. */
function serveHealth(initial: [number, JsonBodyType]) {
  let answer = initial;
  msw.use(http.get(`${API_URL}/readyz`, () => (answer[0] === 0 ? HttpResponse.error() : HttpResponse.json(answer[1], { status: answer[0] }))));
  return (next: [number, JsonBodyType]) => {
    answer = next;
  };
}

/** Renders the shell with the app's own query client, and a way to make the next poll happen now. */
function renderShell() {
  const client = newQueryClient();
  renderWithShell(<main />, client);
  return { client, poll: () => client.refetchQueries({ queryKey: healthKey }) };
}

describe("HealthBanner", () => {
  test("stays empty while the server is ready", async () => {
    const { client } = renderShell();
    await waitFor(() => expect(client.getQueryData(healthKey)).toEqual({ status: "ready", reasons: undefined }));
    expect(region()).toBeEmptyDOMElement();
  });

  test("shows, in the top bar, that live data may be delayed while the server is degraded, and says so when it clears", async () => {
    const set = serveHealth([503, { status: "degraded", reasons: ["database unreachable"] }]);
    const { poll } = renderShell();
    expect(await screen.findByText(DELAYED)).toBeInTheDocument();
    // In the sticky top bar, so it stays in view when the page scrolls.
    expect(screen.getByRole("banner")).toContainElement(region());
    expect(await axe(document.body)).toHaveNoViolations();

    set([200, { status: "ready" }]);
    await poll();
    await waitFor(() => expect(screen.queryByText(DELAYED)).not.toBeInTheDocument());
    expect(region()).toHaveTextContent("Live data is up to date");
  });

  test("keeps the last answer while the server does not answer, and clears on the first ready one", async () => {
    const set = serveHealth([503, { status: "degraded" }]);
    const { poll } = renderShell();
    expect(await screen.findByText(DELAYED)).toBeInTheDocument();
    set([0, null]); // no answer at all: the connection badge's business
    await poll();
    expect(region()).toHaveTextContent(DELAYED);
    set([200, { status: "ready" }]);
    await poll();
    await waitFor(() => expect(screen.queryByText(DELAYED)).not.toBeInTheDocument());
  });

  test("leaves a server that is starting or shutting down to the connection badge", async () => {
    serveHealth([503, { status: "not ready" }]);
    const { client } = renderShell();
    await waitFor(() => expect(client.getQueryData(healthKey)).toMatchObject({ status: "not ready" }));
    expect(region()).toBeEmptyDOMElement();
  });

  test("asks again every HEALTH_POLL_MS and when the tab comes back into focus, overriding the app's query defaults", async () => {
    const { client } = renderShell();
    await waitFor(() => expect(client.getQueryData(healthKey)).toBeDefined());
    const options = client.getQueryCache().find({ queryKey: healthKey })?.observers[0]?.options;
    expect(options).toMatchObject({ refetchInterval: HEALTH_POLL_MS, refetchOnWindowFocus: true, staleTime: 0, retry: false });
  });
});
