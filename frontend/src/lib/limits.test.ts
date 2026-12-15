import { describe, expect, it } from "vitest";

import {
  byShareOfLimit,
  daysSince,
  failOpenText,
  formatSeconds,
  formatShare,
  isNearLimit,
  sourceText,
  usedShare,
} from "@/lib/limits";
import type { PersonSpend } from "@/lib/types";

const person = (over: Partial<PersonSpend>): PersonSpend => ({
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

describe("usedShare", () => {
  it("is spent over limit, null with no limit, and 1 for a zero limit", () => {
    expect(usedShare({ spent: "8", limit: "10" })).toBe(0.8);
    expect(usedShare({ spent: "8", limit: null })).toBeNull();
    expect(usedShare({ spent: "0", limit: "0" })).toBe(1);
  });
});

describe("isNearLimit", () => {
  it("counts 80% or more, and anyone over", () => {
    expect(isNearLimit(person({ spent: "7.99", limit: "10" }))).toBe(false);
    expect(isNearLimit(person({ spent: "8", limit: "10" }))).toBe(true);
    expect(isNearLimit(person({ spent: "1", limit: null }))).toBe(false);
    expect(isNearLimit(person({ spent: "1", limit: null, over: true }))).toBe(true);
  });
});

describe("byShareOfLimit", () => {
  it("puts the most of their limit spent first, and no limit last by spend", () => {
    const rows = [
      person({ subject: "none-small", spent: "1" }),
      person({ subject: "half", spent: "5", limit: "10" }),
      person({ subject: "none-big", spent: "50" }),
      person({ subject: "over", spent: "12", limit: "10" }),
    ];
    expect(rows.sort(byShareOfLimit).map((r) => r.subject)).toEqual([
      "over",
      "half",
      "none-big",
      "none-small",
    ]);
  });
});

describe("formatting", () => {
  it("shows the share as a whole percentage, capped", () => {
    expect(formatShare(0.856)).toBe("85%");
    expect(formatShare(12)).toBe(">999%");
    expect(formatShare(null)).toBe("No limit");
  });
  it("names where a limit comes from", () => {
    expect(sourceText("group", "/team-a")).toBe("Group /team-a");
    expect(sourceText("person", "")).toBe("Personal limit");
    expect(sourceText("none", "")).toBe("No limit set");
  });
  it("names fail-open reasons, and passes unknown ones through", () => {
    expect(failOpenText("owner_lookup")).toBe("API key owner lookup failed");
    expect(failOpenText("new_reason")).toBe("new_reason");
  });
  it("formats ages and days", () => {
    expect(formatSeconds(42.7)).toBe("42s");
    expect(formatSeconds(600)).toBe("10m");
    expect(formatSeconds(7200)).toBe("2h");
    expect(daysSince("2026-12-10T00:00:00Z", Date.parse("2026-12-14T12:00:00Z"))).toBe(4);
  });
});
