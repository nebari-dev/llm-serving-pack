import { describe, expect, it } from "vitest";

import { formatAmount, formatSpend } from "./format";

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
    expect(formatSpend("0.004")).toBe("<$0.01");
    expect(formatSpend("not-a-number")).toBe("not-a-number");
  });
});
