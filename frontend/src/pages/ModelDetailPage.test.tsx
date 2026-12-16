import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import * as appConfig from "@/app/config";
import { renderWithProviders } from "@/test/render";

import { ModelDetailPage } from "./ModelDetailPage";
import { apiKey, rawModel, stubApi } from "./models.fixtures";

function renderAt(path: string, gatewayUrl?: string) {
  vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
    keycloak: { url: "", realm: "", clientId: "" },
    gatewayUrl,
  });
  return renderWithProviders(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/models/:namespace/:name" element={<ModelDetailPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("ModelDetailPage", () => {
  it("shows the endpoint and a curl call with the model ID", async () => {
    stubApi([rawModel()], []);
    renderAt("/models/ns/llama", "https://llm.example.com");

    expect(await screen.findByRole("heading", { level: 1, name: "llama" })).toBeInTheDocument();
    expect(screen.getByRole("figure", { name: "Base URL" })).toHaveTextContent(
      "https://llm.example.com/v1",
    );
    const curl = screen.getByRole("figure", { name: "curl example" });
    expect(curl).toHaveTextContent("curl https://llm.example.com/v1/chat/completions");
    expect(curl).toHaveTextContent('"model":"meta/llama-3"');
    expect(screen.queryByText(/does not publish its endpoint/)).not.toBeInTheDocument();
  });

  it("switches to the Python example", async () => {
    stubApi([rawModel()], []);
    renderAt("/models/ns/llama", "https://llm.example.com");

    await userEvent.click(await screen.findByRole("tab", { name: "Python" }));
    expect(await screen.findByRole("figure", { name: "Python example" })).toHaveTextContent(
      'base_url="https://llm.example.com/v1"',
    );
  });

  it("uses a placeholder and says so when the install has no gateway URL", async () => {
    stubApi([rawModel()], []);
    renderAt("/models/ns/llama");

    expect(await screen.findByRole("figure", { name: "Base URL" })).toHaveTextContent(
      "<gateway-url>/v1",
    );
    expect(screen.getByText(/does not publish its endpoint address/)).toBeInTheDocument();
  });

  it("warns that a model that is not ready yet fails requests", async () => {
    stubApi([rawModel({ Phase: "Downloading", ReadyReplicas: 0 })], []);
    renderAt("/models/ns/llama", "https://llm.example.com");

    expect(await screen.findByText("This model is not ready yet")).toBeInTheDocument();
    expect(
      screen.getByText(/It is downloading\. Requests fail until it is ready\./),
    ).toBeInTheDocument();
  });

  it("lists only this model's keys", async () => {
    stubApi(
      [rawModel()],
      [apiKey({ description: "Mine" }), apiKey({ modelName: "qwen", description: "Other" })],
    );
    renderAt("/models/ns/llama", "https://llm.example.com");

    expect(await screen.findByText("Mine")).toBeInTheDocument();
    expect(screen.queryByText("Other")).not.toBeInTheDocument();
  });

  it("creates a key for this model, and does not link back to the page it is on", async () => {
    stubApi([rawModel()], []);
    const user = userEvent.setup();
    renderAt("/models/ns/llama", "https://llm.example.com");

    await user.click(await screen.findByRole("button", { name: /create new key/i }));
    expect(await screen.findByRole("combobox", { name: "Model" })).toHaveTextContent("ns/llama");

    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByText("API Key Created")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /how to call/i })).not.toBeInTheDocument();
  });

  it("says when the model is not available", async () => {
    stubApi([rawModel()], []);
    renderAt("/models/ns/missing", "https://llm.example.com");

    expect(
      await screen.findByRole("heading", { level: 1, name: "Model not found" }),
    ).toBeInTheDocument();
  });
});
