import { waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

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

    const { findByText, getByRole } = renderWithProviders(<App />);
    expect(getByRole("heading", { level: 1, name: "Models" })).toBeInTheDocument();
    expect(await findByText("No models are available to you yet.")).toBeInTheDocument();
  });

  it("serves the keys page at /keys", async () => {
    window.history.pushState({}, "", "/keys");
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        if (input.startsWith("/api/me")) {
          return Promise.resolve(
            jsonResponse({ username: "jane", name: "Jane Doe", email: "jane@x.io", groups: [] }),
          );
        }
        return Promise.resolve(jsonResponse({ keys: [] }));
      }),
    );

    const { findByRole, getByRole } = renderWithProviders(<App />);
    expect(getByRole("heading", { level: 1, name: "Keys" })).toBeInTheDocument();
    expect(await findByRole("button", { name: /create new key/i })).toBeInTheDocument();
    window.history.pushState({}, "", "/");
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

    // The limit card is on the keys page.
    beforeEach(() => {
      window.history.pushState({}, "", "/keys");
    });

    afterEach(() => {
      window.history.pushState({}, "", "/");
    });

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

  describe("nav and routes", () => {
    function setup(config: Partial<appConfig.AppConfig>, groups: string[], admin = false) {
      vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
        keycloak: { url: "", realm: "", clientId: "" },
        ...config,
      });
      const fn = vi.fn((input: string) => {
        if (input.startsWith("/api/me")) {
          return Promise.resolve(
            jsonResponse({ username: "jane", name: "Jane Doe", email: "jane@x.io", groups, admin }),
          );
        }
        if (input.startsWith("/api/usage/me")) {
          return Promise.resolve(
            jsonResponse({ total: "0", byModel: [], byKey: [], byAgent: null }),
          );
        }
        if (input.startsWith("/api/admin/models")) {
          return Promise.resolve(jsonResponse({ models: [] }));
        }
        if (input.startsWith("/api/models")) {
          return Promise.resolve(jsonResponse({ models: [] }));
        }
        if (input.startsWith("/api/limits")) {
          return Promise.resolve(jsonResponse({ default: null, groups: [], people: [] }));
        }
        return Promise.resolve(jsonResponse({ keys: [] }));
      });
      vi.stubGlobal("fetch", fn);
      return fn;
    }

    afterEach(() => {
      window.history.pushState({}, "", "/");
    });

    it("has the collapse button inside the left nav, not the top bar", async () => {
      setup({}, []);
      const { findByRole } = renderWithProviders(<App />);
      const nav = await findByRole("navigation", { name: "Primary" });
      const button = await findByRole("button", { name: "Collapse sidebar" });
      expect(nav).toContainElement(button);
      button.click();
      expect(await findByRole("button", { name: "Expand sidebar" })).toBeInTheDocument();
    });

    it("offers no Admin group without the usage API or limits", async () => {
      const fn = setup({}, ["/llm-usage-admins"]);
      const { findByRole, queryByText, queryByRole } = renderWithProviders(<App />);
      await findByRole("link", { name: "Keys" });
      await waitFor(() => expect(fn).toHaveBeenCalled());
      expect(queryByText("Admin")).not.toBeInTheDocument();
      expect(queryByRole("link", { name: "Overview" })).not.toBeInTheDocument();
      expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/v1/"))).toBe(false);
    });

    it("offers the usage pages when the install has the usage API", async () => {
      setup({ usage: {} }, []);
      const { findByRole, queryByRole } = renderWithProviders(<App />);
      expect(await findByRole("link", { name: "Overview" })).toHaveAttribute("href", "/usage");
      expect(await findByRole("link", { name: "Spend" })).toHaveAttribute("href", "/usage/spend");
      expect(queryByRole("link", { name: "Limits" })).not.toBeInTheDocument();
    });

    it("keeps the usage pages from someone outside the usage groups", async () => {
      const fn = setup({ usage: { groups: ["/llm-usage-admins"] } }, ["/other"]);
      window.history.pushState({}, "", "/usage/spend");
      const { findByRole, queryByRole } = renderWithProviders(<App />);
      // The page is not theirs: they land on the home page.
      await findByRole("heading", { level: 1, name: "Models" });
      expect(window.location.pathname).toBe("/");
      expect(queryByRole("link", { name: "Overview" })).not.toBeInTheDocument();
      expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/v1/"))).toBe(false);
    });

    it("offers them to a member of a usage group, in either group form", async () => {
      setup({ usage: { groups: ["llm-usage-admins"] } }, ["/llm-usage-admins"]);
      const { findByRole } = renderWithProviders(<App />);
      expect(await findByRole("link", { name: "Traffic" })).toBeInTheDocument();
    });

    it("lists Pricing with the usage pages", async () => {
      setup({ usage: { groups: ["llm-usage-admins"] } }, ["/llm-usage-admins"]);
      const { findByRole } = renderWithProviders(<App />);
      expect(await findByRole("link", { name: "Pricing" })).toHaveAttribute(
        "href",
        "/usage/pricing",
      );
    });

    it("shows Admin > Limits to a limits admin only", async () => {
      setup({ limitsAdminGroups: ["llm-usage-admins"] }, ["/llm-usage-admins"]);
      window.history.pushState({}, "", "/admin/limits");
      const { findByRole } = renderWithProviders(<App />);
      expect(await findByRole("heading", { level: 1, name: "Limits" })).toBeInTheDocument();
      expect(await findByRole("link", { name: "Limits" })).toHaveAttribute("href", "/admin/limits");
    });

    it("shows Admin > Model health when the key manager says the person is an admin", async () => {
      setup({}, [], true);
      window.history.pushState({}, "", "/admin/models");
      const { findByRole } = renderWithProviders(<App />);
      expect(await findByRole("heading", { level: 1, name: "Model health" })).toBeInTheDocument();
      expect(await findByRole("link", { name: "Model health" })).toHaveAttribute(
        "href",
        "/admin/models",
      );
    });

    it("shows Admin > All API keys to an admin only", async () => {
      setup({}, [], true);
      window.history.pushState({}, "", "/admin/keys");
      const { findByRole } = renderWithProviders(<App />);
      expect(await findByRole("heading", { level: 1, name: "API keys" })).toBeInTheDocument();
      expect(await findByRole("link", { name: "All API keys" })).toHaveAttribute(
        "href",
        "/admin/keys",
      );
    });

    it("sends anyone else from Admin > All API keys to the home page", async () => {
      const fn = setup({}, []);
      window.history.pushState({}, "", "/admin/keys");
      const { findByRole, queryByRole } = renderWithProviders(<App />);
      await findByRole("heading", { level: 1, name: "Models" });
      expect(queryByRole("link", { name: "All API keys" })).not.toBeInTheDocument();
      expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/admin/keys"))).toBe(false);
    });

    it("offers My usage only when the install has it", async () => {
      setup({ myUsage: true }, []);
      const { findByRole } = renderWithProviders(<App />);
      expect(await findByRole("link", { name: "Usage" })).toHaveAttribute("href", "/my-usage");
    });

    it("sends anyone to the home page from My usage when the install lacks it", async () => {
      const fn = setup({}, []);
      window.history.pushState({}, "", "/my-usage");
      const { findByRole, queryByRole } = renderWithProviders(<App />);
      await findByRole("heading", { level: 1, name: "Models" });
      expect(window.location.pathname).toBe("/");
      expect(queryByRole("link", { name: "Usage" })).not.toBeInTheDocument();
      expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/usage/"))).toBe(false);
    });

    it("sends anyone else from Admin > Model health to the home page", async () => {
      const fn = setup({}, ["/llm-usage-admins"]);
      window.history.pushState({}, "", "/admin/models");
      const { findByRole, queryByRole } = renderWithProviders(<App />);
      await findByRole("heading", { level: 1, name: "Models" });
      expect(window.location.pathname).toBe("/");
      expect(queryByRole("link", { name: "Model health" })).not.toBeInTheDocument();
      expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/admin/"))).toBe(false);
    });

    it("sends anyone else from Admin > Limits to the home page", async () => {
      setup({ limitsAdminGroups: ["llm-usage-admins"] }, []);
      window.history.pushState({}, "", "/admin/limits");
      const { findByRole, queryByRole } = renderWithProviders(<App />);
      await findByRole("heading", { level: 1, name: "Models" });
      expect(window.location.pathname).toBe("/");
      expect(queryByRole("link", { name: "Limits" })).not.toBeInTheDocument();
    });
  });
});
