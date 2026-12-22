import { describe, expect, it } from "vitest";

import { toModelHealth } from "@/hooks/useAdminModels";
import { rawHealth } from "@/pages/adminModels.fixtures";

import {
  behindSpec,
  formatChange,
  headlineCondition,
  isSwitchedOff,
  needsAttention,
} from "./modelHealth";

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

  // What the operator writes for an endpoint the spec turns off
  // (operator/internal/controller/conditions.go, disabledCondition).
  const switchedOff = {
    type: "InternalEndpointReady",
    status: "False",
    reason: "EndpointDisabled",
    message: "endpoint disabled in spec",
    lastTransitionTime: null,
  };

  it("does not count an endpoint the spec switched off as a fault", () => {
    const ready = toModelHealth(
      rawHealth({ conditions: [switchedOff, cond("ExternalEndpointReady", "True")] }),
    );
    expect(isSwitchedOff(switchedOff)).toBe(true);
    expect(isSwitchedOff(cond("A", "False"))).toBe(false);
    expect(needsAttention(ready)).toBe(false);
    expect(headlineCondition(ready)?.type).toBe("ExternalEndpointReady");

    // A real fault beside it still counts, and is the headline.
    const broken = toModelHealth(rawHealth({ conditions: [switchedOff, cond("Bad", "False")] }));
    expect(needsAttention(broken)).toBe(true);
    expect(headlineCondition(broken)?.type).toBe("Bad");

    // With nothing else to show, the switched-off endpoint is the headline.
    expect(headlineCondition(toModelHealth(rawHealth({ conditions: [switchedOff] })))?.type).toBe(
      "InternalEndpointReady",
    );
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
