import { describe, expect, it } from "vitest";

import { formatAmount } from "./format";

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
