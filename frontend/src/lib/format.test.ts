import { describe, expect, it } from "vitest";

import { money } from "@/usage/lib/format";

import { formatAmount, formatExpiry, formatLastUsed, formatSpend, formatUtcDate } from "./format";

describe("formatAmount", () => {
  it.each([
    ["4.2", "4.20"],
    ["10", "10.00"],
    ["0", "0.00"],
    ["10.", "10.00"],
    ["10.5", "10.50"],
    ["10.505", "10.50"],
    ["0.999", "0.99"],
    ["12345678901234567890.129", "12345678901234567890.12"],
    ["", ""],
    ["-1", "-1"],
    ["1e3", "1e3"],
    ["abc", "abc"],
  ])("%s -> %s", (input, want) => {
    expect(formatAmount(input)).toBe(want);
  });
});

describe("formatSpend", () => {
  it("shows dollars to the cent, and a tiny cost as under a cent", () => {
    expect(formatSpend("1.5")).toBe("$1.50");
    expect(formatSpend("0")).toBe("$0.00");
    expect(formatSpend("0.004")).toBe("$0.0040");
    expect(formatSpend("0.00004")).toBe("<$0.0001");
    expect(formatSpend("not-a-number")).toBe("not-a-number");
  });
});

describe("formatLastUsed", () => {
  const now = Date.UTC(2026, 11, 14, 15, 30);
  const tracked = { available: true, since: "2026-09-15T00:00:00Z" };
  const key = (lastUsedAt: string | null, createdAt = "2026-01-01T00:00:00Z") => ({
    lastUsedAt,
    createdAt,
  });

  it("reads recent use to the hour and older use as a date", () => {
    expect(formatLastUsed(key("2026-12-14T15:00:00Z"), tracked, now)).toBe("This hour");
    expect(formatLastUsed(key("2026-12-14T12:00:00Z"), tracked, now)).toBe("3h ago");
    expect(formatLastUsed(key("2026-12-01T00:00:00Z"), tracked, now)).toBe("Dec 1, 2026");
  });

  it("says never for a key made since the span began, else not since", () => {
    expect(formatLastUsed(key(null, "2026-11-01T00:00:00Z"), tracked, now)).toBe("Never");
    expect(formatLastUsed(key(null), tracked, now)).toBe("Not since Sep 15, 2026");
  });

  it("says unknown when usage can't be read", () => {
    expect(
      formatLastUsed(key("2026-12-14T15:00:00Z"), { available: false, since: null }, now),
    ).toBe("Unknown");
  });
});

describe("formatExpiry", () => {
  const now = Date.UTC(2026, 11, 14, 12);
  it("reads never, expired, hours, days and then a date", () => {
    expect(formatExpiry(undefined, now)).toBe("Never");
    expect(formatExpiry(null, now)).toBe("Never");
    expect(formatExpiry("2026-12-14T11:00:00Z", now)).toBe("Expired");
    expect(formatExpiry("2026-12-14T15:00:00Z", now)).toBe("In 3h");
    expect(formatExpiry("2026-12-15T12:00:00Z", now)).toBe("In 1 day");
    expect(formatExpiry("2026-12-19T12:00:00Z", now)).toBe("In 5 days");
    expect(formatExpiry("2027-03-14T12:00:00Z", now)).toBe("Mar 14, 2027");
  });
});

describe("formatSpend and the usage pages' money", () => {
  it.each(["0", "0.00004", "0.0001", "0.003", "0.0099", "0.01", "1.5"])("agree on %s", (amount) => {
    expect(formatSpend(amount)).toBe(money(Number(amount)));
  });
});

describe("formatUtcDate", () => {
  it("shows the UTC day, whatever the browser's zone", () => {
    expect(formatUtcDate("2027-01-01T00:00:00Z")).toContain("2027");
    expect(formatUtcDate("2027-01-01T00:00:00Z")).toMatch(/Jan/);
    expect(formatUtcDate("nope")).toBe("-");
  });
});
