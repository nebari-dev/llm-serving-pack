import { fireEvent } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";

import * as appConfig from "@/app/config";
import { renderWithProviders } from "@/test/render";

import App from "./App";

const { hydrate } = vi.hoisted(() => ({ hydrate: vi.fn<() => Promise<void>>() }));
vi.mock("@/usage/data/catalog", async (orig) => ({
  ...(await orig<typeof import("@/usage/data/catalog")>()),
  hydrate,
}));
vi.mock("@/usage/UsageArea", () => ({ default: () => <p>usage pages</p> }));

afterEach(() => {
  vi.restoreAllMocks();
  window.history.pushState({}, "", "/");
});

it("loads the usage pages on Try again after a failed load, without a page reload", async () => {
  vi.spyOn(console, "error").mockImplementation(() => {});
  vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
    keycloak: { url: "", realm: "", clientId: "" },
    usage: { groups: [] },
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => ({
      ok: true,
      status: 200,
      json: async () => ({ username: "jane", name: "Jane", email: "j@x.io", groups: [] }),
      text: async () => "",
    })),
  );
  hydrate.mockRejectedValueOnce(new Error("the usage API is away"));
  hydrate.mockRejectedValueOnce(new Error("still away"));
  hydrate.mockResolvedValue(undefined);
  window.history.pushState({}, "", "/usage");

  const { findByRole, findByText } = renderWithProviders(<App />);
  await findByText(/the usage API is away/);
  fireEvent.click(await findByRole("button", { name: "Try again" }));
  await findByText(/still away/);
  fireEvent.click(await findByRole("button", { name: "Try again" }));
  expect(await findByText("usage pages")).toBeInTheDocument();
});
