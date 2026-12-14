import { screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { ModelsPage } from "./ModelsPage";
import { apiKey, rawModel, stubApi } from "./models.fixtures";

function renderPage() {
  return renderWithProviders(
    <MemoryRouter>
      <ModelsPage />
    </MemoryRouter>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("ModelsPage", () => {
  it("shows a card per model with its ID, status and key count", async () => {
    stubApi(
      [
        rawModel(),
        rawModel({
          Name: "qwen",
          ModelName: "qwen",
          Models: ["qwen/qwen3"],
          Phase: "Starting",
          ReadyReplicas: 0,
          DesiredReplicas: 2,
        }),
      ],
      [apiKey(), apiKey({ clientId: "user-jane-2" })],
    );
    renderPage();

    const list = await screen.findByRole("list", { name: "Models" });
    const [llama, qwen] = within(list).getAllByRole("listitem");

    expect(within(llama).getByRole("link", { name: "llama" })).toHaveAttribute(
      "href",
      "/models/ns/llama",
    );
    expect(within(llama).getByText("meta/llama-3")).toBeInTheDocument();
    expect(within(llama).getByText("Ready")).toBeInTheDocument();
    expect(await within(llama).findByText("2")).toBeInTheDocument();

    expect(within(qwen).getByText("Starting")).toBeInTheDocument();
    expect(within(qwen).getByText("0 of 2 replicas ready")).toBeInTheDocument();
    expect(within(qwen).getByText("None yet")).toBeInTheDocument();
  });

  it("names a provider and says it takes any of its model IDs", async () => {
    stubApi(
      [
        rawModel({
          Name: "openrouter",
          ModelName: "openrouter.ai",
          Passthrough: true,
          Provider: "openrouter.ai",
          Models: null,
          ReadyReplicas: 0,
          DesiredReplicas: 0,
        }),
      ],
      [],
    );
    renderPage();

    expect(await screen.findByText("External provider: openrouter.ai")).toBeInTheDocument();
    expect(screen.getByText("Any the provider serves")).toBeInTheDocument();
  });

  it("explains an empty catalog", async () => {
    stubApi([], []);
    renderPage();
    expect(await screen.findByText("No models are available to you yet.")).toBeInTheDocument();
  });
});
