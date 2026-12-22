import { fireEvent, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { LimitsPeople } from "./LimitsPeople";

const row = (over: object) => ({
  subject: "s",
  username: "",
  spent: "0",
  limit: null,
  source: "none",
  group: "",
  over: false,
  recorded: true,
  refusals: 0,
  ...over,
});

const answer = {
  periodStart: "2026-12-01T00:00:00Z",
  resetsAt: "2027-01-01T00:00:00Z",
  currency: "USD",
  people: [
    row({ subject: "sub-low", username: "lou", spent: "1", limit: "10", source: "default" }),
    row({
      subject: "sub-near",
      username: "nia",
      spent: "8.5",
      limit: "10",
      source: "group",
      group: "/team-a",
      refusals: null,
    }),
    row({
      subject: "sub-over",
      spent: "12",
      limit: "10",
      source: "person",
      over: true,
      refusals: 4,
      recorded: false,
    }),
  ],
};

function stub(ok = true) {
  vi.stubGlobal(
    "fetch",
    vi.fn(() =>
      Promise.resolve({
        ok,
        status: ok ? 200 : 503,
        json: async () => answer,
        text: async () => "spend unavailable",
      } as unknown as Response),
    ),
  );
}

function render() {
  renderWithProviders(
    <MemoryRouter>
      <LimitsPeople />
    </MemoryRouter>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe("LimitsPeople", () => {
  it("lists only people near or over their limit, the most spent first", async () => {
    stub();
    render();
    const table = await screen.findByRole("table", { name: "People and their limits" });
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("sub-over");
    expect(rows[0].textContent).toContain("120%");
    expect(rows[0].textContent).toContain("Over");
    expect(rows[0].textContent).toContain("Groups not recorded");
    expect(rows[0].textContent).toContain("4");
    expect(rows[1].textContent).toContain("nia");
    expect(rows[1].textContent).toContain("Group /team-a");
    expect(rows[1].textContent).toContain("Unknown");
    expect(table.textContent).not.toContain("lou");
  });

  it("links each person to their detail page", async () => {
    stub();
    render();
    const link = await screen.findByRole("link", { name: "nia" });
    expect(link.getAttribute("href")).toBe("/admin/limits/people/sub-near");
  });

  it("shows everyone on request", async () => {
    stub();
    render();
    fireEvent.click(await screen.findByRole("button", { name: "Show everyone (3)" }));
    const table = screen.getByRole("table", { name: "People and their limits" });
    expect(within(table).getAllByRole("row")).toHaveLength(4);
    expect(table.textContent).toContain("lou");
  });

  it("says so when spend can't be read", async () => {
    stub(false);
    render();
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load spend");
  });
});
