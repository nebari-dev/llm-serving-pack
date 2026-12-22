import { QueryClient } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { createStore } from "jotai";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";

import type { ModelRef } from "@/lib/types";
import { dialogAtom } from "@/store/dialogAtoms";
import { TestProviders } from "@/test/render";

import { KeyCreatedDialog } from "./KeyCreatedDialog";

function renderOpen(model: ModelRef | undefined) {
  const store = createStore();
  store.set(dialogAtom, { type: "created", clientId: "cid-1", apiKey: "sk-test", model });
  const queryClient = new QueryClient();
  return render(
    <MemoryRouter initialEntries={["/keys"]}>
      <KeyCreatedDialog />
    </MemoryRouter>,
    {
      wrapper: ({ children }) => (
        <TestProviders queryClient={queryClient} store={store}>
          {children}
        </TestProviders>
      ),
    },
  );
}

describe("KeyCreatedDialog", () => {
  it("links to the key's model page", () => {
    renderOpen({ namespace: "ns", name: "llama" });
    expect(screen.getByRole("link", { name: "See how to call llama" })).toHaveAttribute(
      "href",
      "/models/ns/llama",
    );
  });

  it("has no link when the model is unknown", () => {
    renderOpen(undefined);
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });
});
