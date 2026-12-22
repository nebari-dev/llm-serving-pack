import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useSetAtom } from "jotai";
import { useEffect } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { dialogAtom } from "@/store/dialogAtoms";
import { renderWithProviders } from "@/test/render";

import { RenameKeyDialog } from "./RenameKeyDialog";

const key = {
  clientId: "user-jane-1",
  creator: "jane",
  description: "Old name",
  createdAt: "2026-01-02T00:00:00Z",
  modelName: "llama-3",
  namespace: "ns",
};

function Open() {
  const set = useSetAtom(dialogAtom);
  useEffect(() => set({ type: "rename", key }), [set]);
  return <RenameKeyDialog />;
}

afterEach(() => vi.restoreAllMocks());

describe("RenameKeyDialog", () => {
  it("sends the new name to the key's PATCH route", async () => {
    const fn = vi.fn((_input: string, _init?: RequestInit) =>
      Promise.resolve({
        ok: true,
        status: 200,
        json: async () => ({ ...key, description: "New" }),
        text: async () => "",
      } as unknown as Response),
    );
    vi.stubGlobal("fetch", fn);
    renderWithProviders(<Open />);
    const input = await screen.findByLabelText("Name / Description");
    expect(input).toHaveValue("Old name");
    await userEvent.clear(input);
    await userEvent.type(input, "  New  ");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(fn).toHaveBeenCalled());
    const [path, init] = fn.mock.calls[0];
    expect(path).toBe("/api/keys/ns/llama-3/user-jane-1");
    expect(init?.method).toBe("PATCH");
    expect(JSON.parse(String(init?.body))).toEqual({ description: "New" });
  });

  it("keeps the dialog open and says why when the rename fails", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: false,
        status: 403,
        json: async () => ({}),
        text: async () => "forbidden",
      } as unknown as Response),
    );
    renderWithProviders(<Open />);
    const input = await screen.findByLabelText("Name / Description");
    await userEvent.clear(input);
    await userEvent.type(input, "New");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Failed to rename the key");
  });
});
