import { screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import * as appConfig from "@/app/config";
import type { MyUsage } from "@/lib/types";
import { renderWithProviders } from "@/test/render";

import { MyUsagePage } from "./MyUsagePage";

function usage(over: Partial<MyUsage> = {}): MyUsage {
  return {
    subject: "sub-ada",
    periodStart: "2026-12-01T00:00:00Z",
    resetsAt: "2027-01-01T00:00:00Z",
    currency: "USD",
    total: "2.004",
    byModel: [
      { model: "Qwen/Qwen3-32B", spent: "1.5" },
      { model: "meta/llama-3", spent: "0.504" },
    ],
    byKey: [
      { clientId: "user-ada-2", description: "", modelName: "", namespace: "", spent: "1.5" },
      {
        clientId: "user-ada-1",
        description: "Notebook",
        modelName: "llama",
        namespace: "ns",
        spent: "0.5",
      },
      { clientId: "", description: "", modelName: "", namespace: "", spent: "0.004" },
    ],
    byAgent: [{ agent: "", spent: "2.004" }],
    ...over,
  };
}

function stub(status: number, body: unknown) {
  vi.stubGlobal(
    "fetch",
    vi.fn(() =>
      Promise.resolve({
        ok: status < 400,
        status,
        json: async () => body,
        text: async () => (status < 400 ? "" : "spend unavailable"),
      }),
    ),
  );
}

function renderPage() {
  return renderWithProviders(
    <MemoryRouter>
      <MyUsagePage />
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
    keycloak: { url: "", realm: "", clientId: "" },
    myUsage: true,
  });
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("MyUsagePage", () => {
  it("shows the month's total and the breakdowns", async () => {
    stub(200, usage());
    renderPage();

    const heading = await screen.findByRole("heading", { name: "Spent this month" });
    expect(heading.nextElementSibling).toHaveTextContent("$2.00");
    expect(screen.getByText(/December 2026/)).toBeInTheDocument();

    const models = screen.getByRole("table", { name: "By model" });
    const [, qwen] = within(models).getAllByRole("row");
    expect(within(qwen).getByText("Qwen/Qwen3-32B")).toBeInTheDocument();
    expect(within(qwen).getByText("$1.50")).toBeInTheDocument();

    const keys = screen.getByRole("table", { name: "By API key" });
    const [, revoked, notebook, signedIn] = within(keys).getAllByRole("row");
    expect(within(revoked).getByText("Revoked key")).toBeInTheDocument();
    expect(within(notebook).getByText("Notebook")).toBeInTheDocument();
    expect(within(notebook).getByRole("link", { name: "llama" })).toHaveAttribute(
      "href",
      "/models/ns/llama",
    );
    expect(within(signedIn).getByText("Signed-in calls (no key)")).toBeInTheDocument();
    // A cost that two decimals would show as $0.00 is never shown as free.
    expect(within(signedIn).getByText("$0.0040")).toBeInTheDocument();

    const agents = screen.getByRole("table", { name: "By agent" });
    expect(within(agents).getByText("Untagged calls")).toBeInTheDocument();
  });

  it("leaves out the agent table when the install records no agents", async () => {
    stub(200, usage({ byAgent: null }));
    renderPage();
    await screen.findByRole("table", { name: "By model" });
    expect(screen.queryByRole("table", { name: "By agent" })).not.toBeInTheDocument();
  });

  it("says so when there is no spend this month", async () => {
    stub(200, usage({ total: "0", byModel: [], byKey: [], byAgent: [] }));
    renderPage();
    expect(await screen.findByText("No spend this month.")).toBeInTheDocument();
  });

  it("says when spend is unavailable", async () => {
    stub(503, {});
    renderPage();
    expect(
      await screen.findByText("Spend is unavailable right now. Try again shortly."),
    ).toBeInTheDocument();
  });
});
