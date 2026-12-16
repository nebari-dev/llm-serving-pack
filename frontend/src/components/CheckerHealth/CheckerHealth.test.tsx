import { screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { CheckerHealth } from "./CheckerHealth";

const pod = (over: object) => ({
  pod: "checker-a",
  startedAt: "2026-12-14T08:00:00Z",
  checks: 100,
  refusals: 3,
  failOpen: {},
  spendAgeSeconds: 12,
  ...over,
});

function stub(body: unknown, status = 200) {
  vi.stubGlobal(
    "fetch",
    vi.fn(() =>
      Promise.resolve({
        ok: status === 200,
        status,
        json: async () => body,
        text: async () => "checker status is not configured",
      } as unknown as Response),
    ),
  );
}

afterEach(() => vi.restoreAllMocks());

describe("CheckerHealth", () => {
  it("shows the totals, why calls went unchecked, and each pod", async () => {
    stub({
      pods: [
        { address: "10.0.0.1", status: pod({ failOpen: { owner_lookup: 2 } }) },
        {
          address: "10.0.0.2",
          status: pod({
            pod: "checker-b",
            checks: 50,
            refusals: 1,
            failOpen: { owner_lookup: 1, limits: 1 },
          }),
        },
      ],
      totals: {
        checks: 150,
        refusals: 4,
        failOpen: { owner_lookup: 3, limits: 1 },
        since: "2026-12-14T08:00:00Z",
      },
    });
    renderWithProviders(<CheckerHealth />);
    expect(await screen.findByText("Calls checked")).toBeInTheDocument();
    expect(screen.getByText("150")).toBeInTheDocument();
    const reasons = screen.getByRole("table", { name: "Unchecked calls by reason" });
    const rows = within(reasons).getAllByRole("row").slice(1);
    expect(rows[0].textContent).toBe("API key owner lookup failed3");
    expect(rows[1].textContent).toBe("Limits could not be read1");
    const pods = screen.getByRole("table", { name: "Limit checker pods" });
    expect(pods.textContent).toContain("checker-b");
    expect(pods.textContent).toContain("12s ago");
    expect(screen.queryByText(/did not answer/)).not.toBeInTheDocument();
  });

  it("warns about a pod that did not answer and spend that is stale", async () => {
    stub({
      pods: [
        { address: "10.0.0.1", status: pod({ spendAgeSeconds: null }) },
        { address: "10.0.0.2", status: null, error: "no answer" },
      ],
      totals: { checks: 100, refusals: 3, failOpen: {}, since: "2026-12-14T08:00:00Z" },
    });
    renderWithProviders(<CheckerHealth />);
    expect(await screen.findByText("1 of 2 checkers did not answer")).toBeInTheDocument();
    expect(screen.getByText("Spend is stale on one checker")).toBeInTheDocument();
    expect(screen.getByText("Never loaded")).toBeInTheDocument();
    expect(screen.getByText("Not answering")).toBeInTheDocument();
  });

  it("says when no checker is running", async () => {
    stub({ pods: [], totals: { checks: 0, refusals: 0, failOpen: {}, since: null } });
    renderWithProviders(<CheckerHealth />);
    expect(await screen.findByText("No limit checker is running")).toBeInTheDocument();
  });

  it("says when the install does not report checker health", async () => {
    stub(null, 404);
    renderWithProviders(<CheckerHealth />);
    expect(await screen.findByRole("alert")).toHaveTextContent("does not report checker health");
  });
});
