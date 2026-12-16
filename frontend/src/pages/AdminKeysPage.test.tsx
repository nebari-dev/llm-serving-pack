import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { AdminKeysPage } from "./AdminKeysPage";

const key = (over: object) => ({
  clientId: "k",
  creator: "ada",
  description: "",
  createdAt: "2026-11-01T00:00:00Z",
  modelName: "llama-3",
  namespace: "ns",
  lastUsedAt: null,
  ownerSeenAt: null,
  ...over,
});

const answer = {
  keys: [
    key({
      clientId: "k-ada",
      description: "Notebook",
      ownerSeenAt: "2026-12-13T09:00:00Z",
      lastUsedAt: "2026-12-01T00:00:00Z",
    }),
    key({
      clientId: "k-bob",
      creator: "bob",
      description: "Old bot",
      createdAt: "2026-01-01T00:00:00Z",
    }),
  ],
  lastUsed: { available: true, since: "2026-09-15T00:00:00Z" },
  ownerSeen: { available: true, maxAgeDays: 7 },
};

function stub(body: unknown) {
  const fn = vi.fn((_input: string, init?: RequestInit) =>
    Promise.resolve({
      ok: true,
      status: init?.method === "DELETE" ? 204 : 200,
      json: async () => body,
      text: async () => "",
    } as unknown as Response),
  );
  vi.stubGlobal("fetch", fn);
  return fn;
}

function render() {
  renderWithProviders(
    <MemoryRouter>
      <AdminKeysPage />
    </MemoryRouter>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe("AdminKeysPage", () => {
  it("groups keys by owner and marks owners not seen lately", async () => {
    stub(answer);
    render();
    const ada = await screen.findByRole("region", { name: "ada" });
    expect(ada.textContent).toContain("Last signed in");
    expect(within(ada).getByText("Notebook")).toBeInTheDocument();
    const bob = screen.getByRole("region", { name: "bob" });
    expect(within(bob).getByText("Not seen in 7 days")).toBeInTheDocument();
    expect(within(bob).getByText("Not since Sep 15, 2026")).toBeInTheDocument();
    expect(screen.getByText(/1 owner hasn't signed in for 7 days or more/)).toBeInTheDocument();
  });

  it("filters to owners not seen lately", async () => {
    stub(answer);
    render();
    fireEvent.click(
      await screen.findByRole("button", { name: "Show only owners not seen in 7 days" }),
    );
    expect(screen.queryByRole("region", { name: "ada" })).not.toBeInTheDocument();
    expect(screen.getByRole("region", { name: "bob" })).toBeInTheDocument();
  });

  it("shows everyone again once the last away owner's keys are revoked", async () => {
    let keys = answer.keys;
    vi.stubGlobal(
      "fetch",
      vi.fn((_input: string, init?: RequestInit) => {
        if (init?.method === "DELETE") {
          keys = keys.filter((k) => k.clientId !== "k-bob");
        }
        return Promise.resolve({
          ok: true,
          status: init?.method === "DELETE" ? 204 : 200,
          json: async () => ({ ...answer, keys }),
          text: async () => "",
        } as unknown as Response);
      }),
    );
    render();
    fireEvent.click(
      await screen.findByRole("button", { name: "Show only owners not seen in 7 days" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Revoke Old bot" }));
    fireEvent.click(await screen.findByRole("button", { name: "Revoke key" }));

    expect(await screen.findByRole("region", { name: "ada" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "bob" })).not.toBeInTheDocument();
  });

  it("says when sign-ins aren't recorded", async () => {
    stub({ ...answer, ownerSeen: null });
    render();
    expect(await screen.findByText(/Sign-ins aren't recorded on this install/)).toBeInTheDocument();
    expect(screen.queryByText("Not seen in 7 days")).not.toBeInTheDocument();
  });

  it("revokes a key through the admin route after confirming", async () => {
    const fn = stub(answer);
    render();
    fireEvent.click(await screen.findByRole("button", { name: "Revoke Old bot" }));
    fireEvent.click(await screen.findByRole("button", { name: "Revoke key" }));
    await waitFor(() =>
      expect(
        fn.mock.calls.some(
          ([p, init]) => p === "/api/admin/keys/ns/llama-3/k-bob" && init?.method === "DELETE",
        ),
      ).toBe(true),
    );
  });
});
