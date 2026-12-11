import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import * as appConfig from "@/app/config";
import { renderWithProviders } from "@/test/render";

import { LimitsAdmin } from "./LimitsAdmin";

type Reply = { status: number; body?: unknown; text?: string };

function stub(routes: Record<string, Reply | ((init?: RequestInit) => Reply)>) {
  const fn = vi.fn((input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const key = `${method} ${input}`;
    const r = routes[key];
    const reply = typeof r === "function" ? r(init) : r;
    if (!reply) {
      return Promise.reject(new Error(`unexpected ${key}`));
    }
    return Promise.resolve({
      ok: reply.status >= 200 && reply.status < 300,
      status: reply.status,
      json: async () => reply.body,
      text: async () => reply.text ?? "",
    } as unknown as Response);
  });
  vi.stubGlobal("fetch", fn);
  return fn;
}

const admin = { username: "ada", name: "Ada", email: "a@x.io", groups: ["/llm-usage-admins"] };
const plain = { username: "bob", name: "Bob", email: "b@x.io", groups: ["/team-a"] };
const list = {
  default: { limit: "5.00" },
  groups: [{ group: "/org/team-a", limit: "20" }],
  people: [{ subject: "sub-1", username: "jane", limit: null }],
};

function calls(fn: ReturnType<typeof stub>, method: string) {
  return fn.mock.calls.filter(([, init]) => (init as RequestInit | undefined)?.method === method);
}

function configure(groups: string[] | undefined) {
  vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
    keycloak: { url: "", realm: "", clientId: "" },
    limitsAdminGroups: groups,
  });
}

beforeEach(() => {
  configure(["llm-usage-admins"]);
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("LimitsAdmin", () => {
  it("renders nothing for a person outside an admin group, and does not ask for limits", async () => {
    const fn = stub({ "GET /api/me": { status: 200, body: plain } });
    const { container } = renderWithProviders(<LimitsAdmin />);
    await waitFor(() => expect(fn).toHaveBeenCalledTimes(1));
    expect(container).toBeEmptyDOMElement();
    expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/limits"))).toBe(false);
  });

  it.each([
    ["path-form token, name-form config", ["/org/limits-admins"], ["org/limits-admins"], true],
    ["name-form token, path-form config", ["llm-usage-admins"], ["/llm-usage-admins"], true],
    ["nested path, same group", ["/org/limits-admins"], ["/org/limits-admins"], true],
    ["a longer group is not a match", ["/org/limits-admins-x"], ["/org/limits-admins"], false],
  ])("matches admin groups across forms: %s", async (_name, groups, config, shown) => {
    vi.spyOn(appConfig, "getAppConfig").mockReturnValue({
      keycloak: { url: "", realm: "", clientId: "" },
      limitsAdminGroups: config,
    });
    stub({
      "GET /api/me": { status: 200, body: { ...plain, groups } },
      "GET /api/limits": { status: 200, body: list },
    });
    const { container } = renderWithProviders(<LimitsAdmin />);
    if (shown) {
      expect(await screen.findByText("/org/team-a")).toBeInTheDocument();
    } else {
      await waitFor(() => expect(fetch).toHaveBeenCalled());
      expect(container).toBeEmptyDOMElement();
    }
  });

  it("lists the default, groups and people with their usernames", async () => {
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
    });
    renderWithProviders(<LimitsAdmin />);
    expect(await screen.findByText(/\$5\.00/)).toBeInTheDocument();
    expect(screen.getByText("/org/team-a")).toBeInTheDocument();
    expect(screen.getByText("$20.00")).toBeInTheDocument();
    expect(screen.getByText("jane")).toBeInTheDocument();
    expect(screen.getByText("No limit")).toBeInTheDocument();
  });

  it("says no default is set when the server answers default null", async () => {
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: { default: null, groups: null, people: null } },
    });
    renderWithProviders(<LimitsAdmin />);
    expect(await screen.findByText("No default is set.")).toBeInTheDocument();
  });

  it("hides itself when limits are off (404)", async () => {
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 404, text: "404 page not found" },
    });
    const { container } = renderWithProviders(<LimitsAdmin />);
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });

  it("saves a group limit with a string amount", async () => {
    const user = userEvent.setup();
    const fn = stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "PUT /api/limits/groups": { status: 200, body: { group: "/org/x", limit: "7.50" } },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("/org/team-a");
    const form = screen.getByRole("form", { name: "Group limit" });
    await user.type(within(form).getByLabelText("Group"), "/org/x");
    await user.type(within(form).getByLabelText(/amount/i), "7.50");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls(fn, "PUT")).toHaveLength(1));
    const [path, init] = calls(fn, "PUT")[0];
    expect(path).toBe("/api/limits/groups");
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({
      group: "/org/x",
      limit: "7.50",
    });
  });

  it("saves a personal limit and a no-limit entry as null", async () => {
    const user = userEvent.setup();
    const fn = stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "PUT /api/limits/people": { status: 200, body: {} },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("jane");
    const form = screen.getByRole("form", { name: "Personal limit" });
    await user.type(within(form).getByLabelText(/subject/i), " sub-2 ");
    await user.type(within(form).getByLabelText(/name/i), "Kim");
    await user.click(within(form).getByRole("button", { name: "Set no limit" }));
    await waitFor(() => expect(calls(fn, "PUT")).toHaveLength(1));
    const [, init] = calls(fn, "PUT")[0];
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({
      subject: "sub-2",
      name: "Kim",
      limit: null,
    });
  });

  it("saves the default", async () => {
    const user = userEvent.setup();
    const fn = stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "PUT /api/limits/default": { status: 200, body: { limit: "0" } },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("/org/team-a");
    const form = screen.getByRole("form", { name: "Default limit" });
    await user.type(within(form).getByLabelText(/amount/i), "0");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls(fn, "PUT")).toHaveLength(1));
    const [, init] = calls(fn, "PUT")[0];
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({ limit: "0" });
  });

  it("removes a group and a person by query parameter", async () => {
    const user = userEvent.setup();
    const fn = stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "DELETE /api/limits/groups?group=%2Forg%2Fteam-a": { status: 204 },
      "DELETE /api/limits/people?subject=sub-1": { status: 204 },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("jane");
    await user.click(screen.getByRole("button", { name: "Remove limit for /org/team-a" }));
    await user.click(screen.getByRole("button", { name: "Remove limit for jane" }));
    await waitFor(() => expect(calls(fn, "DELETE")).toHaveLength(2));
  });

  it("shows the server's text on a 400", async () => {
    const user = userEvent.setup();
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "PUT /api/limits/groups": { status: 400, text: "limit must be a decimal\n" },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("/org/team-a");
    const form = screen.getByRole("form", { name: "Group limit" });
    await user.type(within(form).getByLabelText("Group"), "g");
    await user.type(within(form).getByLabelText(/amount/i), "abc");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    expect(await within(form).findByRole("alert")).toHaveTextContent(/^limit must be a decimal$/);
  });

  it("renders nothing and asks for nothing when the config lists no admin groups", async () => {
    configure(undefined);
    const fn = stub({ "GET /api/me": { status: 200, body: admin } });
    const { container } = renderWithProviders(<LimitsAdmin />);
    await waitFor(() => expect(fn).toHaveBeenCalledTimes(1));
    expect(container).toBeEmptyDOMElement();
    expect(fn.mock.calls.some(([p]) => String(p).startsWith("/api/limits"))).toBe(false);
  });

  it("renders nothing while loading", async () => {
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
    });
    renderWithProviders(<LimitsAdmin />);
    expect(screen.queryByText(/loading/i)).not.toBeInTheDocument();
    await screen.findByText("jane");
  });

  it("hides itself when the server says the caller is not an admin (403)", async () => {
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 403, text: "forbidden: not a limits admin" },
    });
    const { container } = renderWithProviders(<LimitsAdmin />);
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(container).toBeEmptyDOMElement());
    expect(screen.queryByText(/forbidden/i)).not.toBeInTheDocument();
  });

  it("removes the default", async () => {
    const user = userEvent.setup();
    const fn = stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "DELETE /api/limits/default": { status: 204 },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText(/\$5\.00/);
    await user.click(screen.getByRole("button", { name: "Remove limit for the default" }));
    await waitFor(() => expect(calls(fn, "DELETE")).toHaveLength(1));
    expect(calls(fn, "DELETE")[0][0]).toBe("/api/limits/default");
  });

  it("shows the server's text when a removal is refused", async () => {
    const user = userEvent.setup();
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "DELETE /api/limits/people?subject=sub-1": { status: 400, text: "subject is required" },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("jane");
    await user.click(screen.getByRole("button", { name: "Remove limit for jane" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("subject is required");
  });

  it("does not show a server error's text for a 500", async () => {
    const user = userEvent.setup();
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "DELETE /api/limits/people?subject=sub-1": {
        status: 500,
        text: "writing limit failed: boom",
      },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("jane");
    await user.click(screen.getByRole("button", { name: "Remove limit for jane" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/something went wrong/i);
    expect(alert).not.toHaveTextContent("boom");
  });

  it("links the error to the inputs", async () => {
    const user = userEvent.setup();
    stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "PUT /api/limits/groups": { status: 400, text: "limit must be a decimal" },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("/org/team-a");
    const form = screen.getByRole("form", { name: "Group limit" });
    await user.type(within(form).getByLabelText("Group"), "g");
    await user.type(within(form).getByLabelText("Amount (USD)"), "abc");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    const alert = await within(form).findByRole("alert");
    const input = within(form).getByLabelText("Amount (USD)");
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(input.getAttribute("aria-describedby")).toBe(alert.id);
  });

  it("pre-fills the stored name when editing a person, so a save keeps it", async () => {
    const user = userEvent.setup();
    const fn = stub({
      "GET /api/me": { status: 200, body: admin },
      "GET /api/limits": { status: 200, body: list },
      "PUT /api/limits/people": { status: 200, body: {} },
    });
    renderWithProviders(<LimitsAdmin />);
    await screen.findByText("jane");
    await user.click(screen.getByRole("button", { name: "Edit limit for jane" }));
    const form = screen.getByRole("form", { name: "Personal limit" });
    expect(within(form).getByLabelText("Subject (user id)")).toHaveValue("sub-1");
    expect(within(form).getByLabelText("Name (optional)")).toHaveValue("jane");
    await user.type(within(form).getByLabelText("Amount (USD)"), "3");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls(fn, "PUT")).toHaveLength(1));
    const [, init] = calls(fn, "PUT")[0];
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({
      subject: "sub-1",
      name: "jane",
      limit: "3",
    });
  });
});
