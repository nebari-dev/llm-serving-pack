import { screen, waitFor } from "@testing-library/react";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";

import { renderWithProviders } from "@/test/render";

import { LimitCard } from "./LimitCard";

function stub(status: number, body: unknown, text = "") {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockResolvedValue({
      ok: status >= 200 && status < 300,
      status,
      json: async () => body,
      text: async () => text,
    } as unknown as Response),
  );
}

const mine = {
  subject: "u1",
  spent: "4.20",
  limit: "10.00",
  source: "group",
  group: "/org/team-a",
  periodStart: "2026-12-01T00:00:00Z",
  resetsAt: "2027-01-01T00:00:00Z",
  currency: "USD",
  over: false,
};

// Pin a zone west of UTC: the reset date must still read as the UTC date.
const originalTZ = process.env.TZ;
beforeAll(() => {
  process.env.TZ = "America/New_York";
});
afterAll(() => {
  if (originalTZ === undefined) {
    delete process.env.TZ;
  } else {
    process.env.TZ = originalTZ;
  }
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("LimitCard", () => {
  it("shows spent, limit, source and the reset date", async () => {
    stub(200, mine);
    renderWithProviders(<LimitCard />);
    expect(await screen.findByText("$4.20")).toBeInTheDocument();
    expect(screen.getByText("$10.00")).toBeInTheDocument();
    expect(screen.getByText("From group /org/team-a")).toBeInTheDocument();
    expect(screen.getByText(/Jan 1, 2027/)).toBeInTheDocument();
  });

  it("shows amounts with two decimals", async () => {
    stub(200, { ...mine, spent: "4.2", limit: "10" });
    renderWithProviders(<LimitCard />);
    expect(await screen.findByText("$4.20")).toBeInTheDocument();
    expect(screen.getByText("$10.00")).toBeInTheDocument();
  });

  it("renders nothing while loading", () => {
    stub(200, mine);
    const { container } = renderWithProviders(<LimitCard />);
    expect(container).toBeEmptyDOMElement();
  });

  it("shows a generic message for other errors", async () => {
    stub(500, null, "reading limits failed: boom");
    renderWithProviders(<LimitCard />);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load your limit/i);
    expect(alert).not.toHaveTextContent("boom");
  });

  it("shows No limit when the limit is null", async () => {
    stub(200, { ...mine, limit: null, source: "none", group: "" });
    renderWithProviders(<LimitCard />);
    expect(await screen.findByText("No limit")).toBeInTheDocument();
    expect(screen.getByText("None set")).toBeInTheDocument();
  });

  it("says so when the person is over the limit", async () => {
    stub(200, { ...mine, spent: "10.00", over: true });
    renderWithProviders(<LimitCard />);
    expect(await screen.findByText(/reached your limit/i)).toBeInTheDocument();
  });

  it("hides itself when limits are off (404)", async () => {
    stub(404, null, "404 page not found");
    const { container } = renderWithProviders(<LimitCard />);
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    await waitFor(() => expect(container).toBeEmptyDOMElement());
    expect(screen.queryByText(/failed/i)).not.toBeInTheDocument();
  });

  it("explains a slow OpenMeter (503)", async () => {
    stub(503, null, "spend unavailable");
    renderWithProviders(<LimitCard />);
    expect(await screen.findByText(/spend is unavailable/i)).toBeInTheDocument();
  });
});
