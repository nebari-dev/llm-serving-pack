import { screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { AdminModelDetailPage } from "./AdminModelDetailPage";
import { rawHealth, stubAdminApi } from "./adminModels.fixtures";

function renderAt(path: string) {
  return renderWithProviders(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/admin/models/:kind/:namespace/:name" element={<AdminModelDetailPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("AdminModelDetailPage", () => {
  it("shows the model's details and every condition", async () => {
    stubAdminApi([
      rawHealth({
        groups: ["/ml"],
        public: false,
        conditions: [
          {
            type: "ExternalEndpointReady",
            status: "False",
            reason: "RouteNotAccepted",
            message: "route not accepted by the gateway",
            lastTransitionTime: "2026-12-02T10:00:00Z",
          },
          {
            type: "SecurityPoliciesReady",
            status: "True",
            reason: "Applied",
            message: "",
            lastTransitionTime: null,
          },
        ],
      }),
    ]);
    renderAt("/admin/models/llmmodel/ns/llama");

    expect(await screen.findByRole("heading", { level: 1, name: "llama" })).toBeInTheDocument();
    expect(screen.getByText("Groups: /ml")).toBeInTheDocument();
    expect(screen.getByText("1 ready of 1")).toBeInTheDocument();
    expect(screen.getByText("15Gi")).toBeInTheDocument();

    const table = screen.getByRole("table", { name: "Conditions" });
    const [, first, second] = within(table).getAllByRole("row");
    expect(within(first).getByText("ExternalEndpointReady")).toBeInTheDocument();
    expect(within(first).getByText("route not accepted by the gateway")).toBeInTheDocument();
    expect(within(second).getByText("SecurityPoliciesReady")).toBeInTheDocument();
    expect(within(second).getAllByText("—").length).toBeGreaterThan(0);
  });

  it("warns when the operator is behind the spec", async () => {
    stubAdminApi([rawHealth({ generation: 3, observedGeneration: 2 })]);
    renderAt("/admin/models/llmmodel/ns/llama");
    expect(
      await screen.findByText("The operator has not caught up with the latest change"),
    ).toBeInTheDocument();
  });

  it("says how to follow a download, since progress is not reported", async () => {
    stubAdminApi([rawHealth({ phase: "Downloading", modelSize: "", readyReplicas: 0 })]);
    renderAt("/admin/models/llmmodel/ns/llama");
    expect(await screen.findByText("Downloading the model weights")).toBeInTheDocument();
    expect(screen.getByText("Not known until the download ends")).toBeInTheDocument();
  });

  it("tells an LLMModel from a PassthroughModel with the same name", async () => {
    stubAdminApi([
      rawHealth(),
      rawHealth({ kind: "PassthroughModel", provider: "openrouter.ai", conditions: [] }),
    ]);
    renderAt("/admin/models/passthroughmodel/ns/llama");
    expect(await screen.findByText("openrouter.ai")).toBeInTheDocument();
    expect(screen.getByText(/has reported no conditions/)).toBeInTheDocument();
  });

  it("says when the model is gone", async () => {
    stubAdminApi([]);
    renderAt("/admin/models/llmmodel/ns/llama");
    expect(await screen.findByRole("heading", { name: "Model not found" })).toBeInTheDocument();
  });
});
