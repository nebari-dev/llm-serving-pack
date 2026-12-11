import { waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import * as appConfig from "@/app/config";
import { renderWithProviders } from "@/test/render";

import App from "./App";

function jsonResponse(body: unknown) {
  return { ok: true, status: 200, json: async () => body, text: async () => "" } as Response;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("App", () => {
  it("renders the page shell", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        if (input.startsWith("/api/me")) {
          return Promise.resolve(
            jsonResponse({ username: "jane", name: "Jane Doe", email: "jane@x.io", groups: [] }),
          );
        }
        if (input.startsWith("/api/models")) {
          return Promise.resolve(jsonResponse({ models: [] }));
        }
        return Promise.resolve(jsonResponse({ keys: [] }));
      }),
    );

    const { findByRole, getByText } = renderWithProviders(<App />);
    expect(getByText("LLM API Key Manager", { selector: "h1" })).toBeInTheDocument();
    expect(await findByRole("button", { name: /create new key/i })).toBeInTheDocument();
  });

  describe("limit card", () => {
    function stubApi() {
      const fn = vi.fn((input: string) => {
        if (input.startsWith("/api/me")) {
          return Promise.resolve(
            jsonResponse({ username: "jane", name: "Jane Doe", email: "jane@x.io", groups: [] }),
          );
        }
        if (input.startsWith("/api/models")) {
          return Promise.resolve(jsonResponse({ models: [] }));
        }
        if (input.startsWith("/api/limits/me")) {
          return Promise.resolve(
            jsonResponse({
              subject: "u1",
              spent: "4.20",
              limit: "10.00",
              source: "default",
              group: "",
              periodStart: "2026-12-01T00:00:00Z",
              resetsAt: "2027-01-01T00:00:00Z",
              currency: "USD",
              over: false,
            }),
          );
        }
        return Promise.resolve(jsonResponse({ keys: [] }));
      });
      vi.stubGlobal("fetch", fn);
      return fn;
    }

    function configure(limitsAdminGroups: string[] | undefined) {
      vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
        keycloak: { url: "", realm: "", clientId: "" },
        limitsAdminGroups,
      });
    }

    it("is not rendered and never asks for the limit when limits are off", async () => {
      configure(undefined);
      const fn = stubApi();
      const { findByRole, queryByText } = renderWithProviders(<App />);
      await findByRole("button", { name: /create new key/i });
      await waitFor(() => expect(fn).toHaveBeenCalled());
      expect(queryByText("My spend limit")).not.toBeInTheDocument();
      expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/limits"))).toBe(false);
    });

    it("is rendered when the config carries limitsAdminGroups", async () => {
      configure(["llm-usage-admins"]);
      stubApi();
      const { findByText } = renderWithProviders(<App />);
      expect(await findByText("My spend limit")).toBeInTheDocument();
    });
  });
});
