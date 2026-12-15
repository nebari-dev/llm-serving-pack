import { describe, expect, it } from "vitest";

import { toModelHealth } from "@/hooks/useAdminModels";
import { rawHealth } from "@/pages/adminModels.fixtures";

import { behindSpec, formatChange, headlineCondition, needsAttention } from "./modelHealth";

const cond = (type: string, status: string) => ({
  type,
  status,
  reason: "",
  message: "",
  lastTransitionTime: null,
});

describe("modelHealth", () => {
  it("needs attention when not Ready or a condition is False, not for Unknown alone", () => {
    expect(needsAttention(toModelHealth(rawHealth()))).toBe(false);
    expect(needsAttention(toModelHealth(rawHealth({ phase: "Starting" })))).toBe(true);
    expect(needsAttention(toModelHealth(rawHealth({ phase: "Mystery" })))).toBe(true);
    expect(needsAttention(toModelHealth(rawHealth({ conditions: [cond("A", "Unknown")] })))).toBe(
      false,
    );
    expect(needsAttention(toModelHealth(rawHealth({ conditions: [cond("A", "False")] })))).toBe(
      true,
    );
  });

  it("headlines the newest False condition, else the newest", () => {
    const m = toModelHealth(
      rawHealth({ conditions: [cond("New", "True"), cond("Bad", "False"), cond("Old", "False")] }),
    );
    expect(headlineCondition(m)?.type).toBe("Bad");
    expect(
      headlineCondition(toModelHealth(rawHealth({ conditions: [cond("New", "True")] })))?.type,
    ).toBe("New");
    expect(headlineCondition(toModelHealth(rawHealth({ conditions: null })))).toBeUndefined();
  });

  it("is behind the spec only once the operator has seen a generation", () => {
    expect(behindSpec(toModelHealth(rawHealth({ generation: 3, observedGeneration: 2 })))).toBe(
      true,
    );
    expect(behindSpec(toModelHealth(rawHealth({ generation: 3, observedGeneration: 0 })))).toBe(
      false,
    );
    expect(behindSpec(toModelHealth(rawHealth({ generation: 3, observedGeneration: 3 })))).toBe(
      false,
    );
  });

  it("formats a missing or bad time as a dash", () => {
    expect(formatChange(null)).toBe("—");
    expect(formatChange("nope")).toBe("—");
    expect(formatChange("2026-12-02T10:00:00Z")).not.toBe("—");
  });
});
