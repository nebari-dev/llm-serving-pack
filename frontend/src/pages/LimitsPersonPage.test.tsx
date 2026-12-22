import { screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { LimitsPersonPage } from "./LimitsPersonPage";

const detail = {
  subject: "sub-a",
  username: "alice",
  spent: "19.5",
  limit: "20",
  source: "group",
  group: "/team-g",
  over: false,
  recorded: true,
  refusals: 3,
  periodStart: "2026-12-01T00:00:00Z",
  resetsAt: "2027-01-01T00:00:00Z",
  currency: "USD",
  groups: ["/team-g", "/team-h"],
  groupsRecordedAt: "2026-12-09T08:00:00Z",
  personalLimit: null,
  groupLimits: [
    { group: "/team-g", limit: "20" },
    { group: "/team-h", limit: "10" },
  ],
  defaultLimit: { limit: "5" },
};

const key = (over: object) => ({
  clientId: "k",
  creator: "alice",
  description: "",
  createdAt: "2026-11-01T00:00:00Z",
  modelName: "llama-3",
  namespace: "ns",
  lastUsedAt: null,
  ownerSeenAt: null,
  ...over,
});

function stub(person: object, admin: boolean) {
  const fn = vi.fn((input: string) => {
    const body = input.startsWith("/api/me")
      ? { username: "root", groups: [], admin }
      : input.startsWith("/api/admin/keys")
        ? {
            keys: [
              key({ clientId: "k-mine", description: "Notebook", creatorSubject: "sub-a" }),
              key({ clientId: "k-inferred", description: "Old bot", inferredSubject: "sub-a" }),
              key({ clientId: "k-other", description: "Not hers", creatorSubject: "sub-b" }),
            ],
            lastUsed: null,
            ownerSeen: null,
          }
        : person;
    return Promise.resolve({
      ok: true,
      status: 200,
      json: async () => body,
      text: async () => "",
    } as unknown as Response);
  });
  vi.stubGlobal("fetch", fn);
  return fn;
}

function render(path = "/admin/limits/people/sub-a") {
  renderWithProviders(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/admin/limits/people/:subject" element={<LimitsPersonPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe("LimitsPersonPage", () => {
  it("shows the spend, the limit that applies and why, and the recorded groups", async () => {
    const fetch = stub(detail, false);
    render();
    expect(await screen.findByRole("heading", { name: "alice" })).toBeInTheDocument();
    expect(fetch).toHaveBeenCalledWith("/api/limits/spend/sub-a", expect.anything());
    expect(screen.getByText("$19.50")).toBeInTheDocument();
    expect(screen.getByText("97%")).toBeInTheDocument();
    const why = screen.getByRole("table", { name: "Limits that could apply" });
    const rows = within(why).getAllByRole("row").slice(1);
    expect(rows.map((r) => r.textContent)).toEqual([
      "Personal limitNot set",
      "Group /team-g$20.00Applies",
      "Group /team-h$10.00",
      "Default$5.00",
    ]);
    expect(screen.getByRole("list", { name: "Groups" }).textContent).toBe("/team-g/team-h");
    // Only an admin who may see everyone's keys sees theirs.
    expect(screen.queryByRole("heading", { name: "API keys" })).not.toBeInTheDocument();
  });

  it("lists their keys for an admin, by creator or inferred subject", async () => {
    stub(detail, true);
    render();
    const keys = await screen.findByRole("table", { name: "Their API keys" });
    expect(keys.textContent).toContain("Notebook");
    expect(keys.textContent).toContain("Old bot");
    expect(keys.textContent).not.toContain("Not hers");
  });

  it("warns when there is no record of their groups", async () => {
    stub(
      {
        ...detail,
        recorded: false,
        groups: [],
        groupsRecordedAt: null,
        groupLimits: [],
        source: "default",
        group: "",
      },
      false,
    );
    render();
    expect(await screen.findByText("No record of their groups")).toBeInTheDocument();
  });

  it("asks for a subject with a slash in it as one path segment", async () => {
    const fetch = stub({ ...detail, subject: "a/b" }, false);
    render(`/admin/limits/people/${encodeURIComponent("a/b")}`);
    await screen.findByRole("heading", { name: "alice" });
    expect(fetch).toHaveBeenCalledWith("/api/limits/spend/a%2Fb", expect.anything());
  });
});
