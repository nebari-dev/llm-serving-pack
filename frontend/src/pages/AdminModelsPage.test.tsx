import { screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { AdminModelsPage } from "./AdminModelsPage";
import { rawHealth, stubAdminApi } from "./adminModels.fixtures";

function renderPage() {
  return renderWithProviders(
    <MemoryRouter>
      <AdminModelsPage />
    </MemoryRouter>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("AdminModelsPage", () => {
  it("lists every model with its status and the condition that matters", async () => {
    stubAdminApi([
      rawHealth(),
      rawHealth({
        name: "qwen",
        namespace: "team-b",
        phase: "Degraded",
        readyReplicas: 1,
        desiredReplicas: 2,
        conditions: [
          {
            type: "InferencePoolReady",
            status: "Unknown",
            reason: "EndpointPickerPending",
            message: "",
            lastTransitionTime: "2026-12-03T10:00:00Z",
          },
          {
            type: "ExternalEndpointReady",
            status: "False",
            reason: "RouteNotAccepted",
            message: "route not accepted",
            lastTransitionTime: "2026-12-02T10:00:00Z",
          },
        ],
      }),
      rawHealth({
        kind: "PassthroughModel",
        name: "openrouter",
        provider: "openrouter.ai",
        modelIds: [],
        readyReplicas: 0,
        desiredReplicas: 0,
        conditions: [],
      }),
    ]);
    renderPage();

    expect(await screen.findByText("1 of 3 models need attention.")).toBeInTheDocument();
    const table = screen.getByRole("table", { name: "Model health" });
    const [, llama, qwen, provider] = within(table).getAllByRole("row");

    expect(within(llama).getByRole("link", { name: "llama" })).toHaveAttribute(
      "href",
      "/admin/models/llmmodel/ns/llama",
    );
    expect(within(llama).getByText("Ready")).toBeInTheDocument();

    // The False condition wins over a newer Unknown one.
    expect(within(qwen).getByText("Degraded")).toBeInTheDocument();
    expect(within(qwen).getByText("1 of 2 replicas ready")).toBeInTheDocument();
    expect(within(qwen).getByText("False")).toBeInTheDocument();
    expect(within(qwen).getByText(/RouteNotAccepted/)).toBeInTheDocument();

    expect(within(provider).getByRole("link", { name: "openrouter" })).toHaveAttribute(
      "href",
      "/admin/models/passthroughmodel/ns/openrouter",
    );
    expect(within(provider).getByText("openrouter.ai")).toBeInTheDocument();
    expect(within(provider).getByText("None reported")).toBeInTheDocument();
  });

  it("shows an endpoint the spec switched off as Off, not as a fault", async () => {
    stubAdminApi([
      rawHealth({
        conditions: [
          {
            type: "InternalEndpointReady",
            status: "False",
            reason: "EndpointDisabled",
            message: "endpoint disabled in spec",
            lastTransitionTime: null,
          },
        ],
      }),
    ]);
    renderPage();
    expect(await screen.findByText("All 1 models are ready.")).toBeInTheDocument();
    expect(screen.getByText("Off")).toBeInTheDocument();
    expect(screen.queryByText("False")).not.toBeInTheDocument();
  });

  it("says so when every model is ready", async () => {
    stubAdminApi([rawHealth(), rawHealth({ name: "qwen" })]);
    renderPage();
    expect(await screen.findByText("All 2 models are ready.")).toBeInTheDocument();
  });

  it("has an empty state", async () => {
    stubAdminApi([]);
    renderPage();
    expect(await screen.findByText("No models are deployed.")).toBeInTheDocument();
  });

  it("shows the server's refusal", async () => {
    stubAdminApi([], 403);
    renderPage();
    expect(await screen.findByText(/Failed to load model health/)).toBeInTheDocument();
  });
});
