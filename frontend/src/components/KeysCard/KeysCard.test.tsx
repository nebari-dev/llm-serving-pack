import { screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import * as appConfig from "@/app/config";
import { renderWithProviders } from "@/test/render";

import { KeysCard } from "./KeysCard";

function stubKeys(body: unknown, ok = true, status = 200) {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockResolvedValue({
      ok,
      status,
      json: async () => body,
      text: async () => "boom",
    } as unknown as Response),
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("KeysCard", () => {
  it("shows the empty state when there are no keys", async () => {
    stubKeys({ keys: [] });
    renderWithProviders(
      <MemoryRouter>
        <KeysCard />
      </MemoryRouter>,
    );
    expect(
      await screen.findByText("No API keys yet. Create one to call a model."),
    ).toBeInTheDocument();
  });

  it("renders a row per key", async () => {
    stubKeys({
      keys: [
        {
          clientId: "user-jane-1",
          creator: "jane",
          description: "Research notebook",
          createdAt: "2026-01-02T00:00:00Z",
          modelName: "llama-3",
          namespace: "ns",
        },
      ],
    });
    renderWithProviders(
      <MemoryRouter>
        <KeysCard />
      </MemoryRouter>,
    );
    expect(await screen.findByText("Research notebook")).toBeInTheDocument();
    expect(screen.getByText("user-jane-1")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "llama-3" })).toHaveAttribute(
      "href",
      "/models/ns/llama-3",
    );
  });

  it("lists only one model's keys when given a model", async () => {
    stubKeys({
      keys: [
        {
          clientId: "a",
          creator: "jane",
          description: "For llama",
          createdAt: "2026-01-02T00:00:00Z",
          modelName: "llama-3",
          namespace: "ns",
        },
        {
          clientId: "b",
          creator: "jane",
          description: "For qwen",
          createdAt: "2026-01-02T00:00:00Z",
          modelName: "qwen",
          namespace: "ns",
        },
      ],
    });
    renderWithProviders(
      <MemoryRouter>
        <KeysCard model={{ namespace: "ns", name: "qwen" }} title="Your keys" />
      </MemoryRouter>,
    );
    expect(await screen.findByText("For qwen")).toBeInTheDocument();
    expect(screen.queryByText("For llama")).not.toBeInTheDocument();
  });

  it("says when there are no keys for the model", async () => {
    stubKeys({ keys: [] });
    renderWithProviders(
      <MemoryRouter>
        <KeysCard model={{ namespace: "ns", name: "qwen" }} />
      </MemoryRouter>,
    );
    expect(
      await screen.findByText("You have no keys for this model yet. Create one to call it."),
    ).toBeInTheDocument();
  });

  it("shows an error state when the request fails", async () => {
    stubKeys({}, false, 500);
    renderWithProviders(
      <MemoryRouter>
        <KeysCard />
      </MemoryRouter>,
    );
    await waitFor(() => expect(screen.getByText(/Failed to load keys/i)).toBeInTheDocument());
  });
});

describe("KeysCard spend per key", () => {
  it("shows each key's spend this month when the install offers My usage", async () => {
    vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
      keycloak: { url: "", realm: "", clientId: "" },
      myUsage: true,
    });
    const key = (clientId: string) => ({
      clientId,
      creator: "jane",
      description: clientId,
      createdAt: "2026-01-02T00:00:00Z",
      modelName: "llama-3",
      namespace: "ns",
    });
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) =>
        Promise.resolve({
          ok: true,
          status: 200,
          json: async () =>
            input.startsWith("/api/usage/me")
              ? { byKey: [{ clientId: "user-jane-1", spent: "3.2" }], byModel: [], byAgent: null }
              : { keys: [key("user-jane-1"), key("user-jane-2")] },
          text: async () => "",
        }),
      ),
    );
    renderWithProviders(
      <MemoryRouter>
        <KeysCard />
      </MemoryRouter>,
    );
    expect(await screen.findByRole("columnheader", { name: "This month" })).toBeInTheDocument();
    expect(await screen.findByText("$3.20")).toBeInTheDocument();
    expect(screen.getByText("$0.00")).toBeInTheDocument();
  });

  it("has no spend column, and asks for no spend, without My usage", async () => {
    const fn = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ keys: [] }),
      text: async () => "",
    });
    vi.stubGlobal("fetch", fn);
    renderWithProviders(
      <MemoryRouter>
        <KeysCard />
      </MemoryRouter>,
    );
    await screen.findByText("No API keys yet. Create one to call a model.");
    expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/usage/"))).toBe(false);
  });
});
