import { describe, expect, it } from "vitest";

import { modelStatus } from "./modelStatus";
import type { Model } from "./types";

function model(over: Partial<Model>): Model {
  return {
    name: "m",
    namespace: "ns",
    modelIds: ["m"],
    passthrough: false,
    provider: "",
    public: true,
    groups: [],
    phase: "Ready",
    readyReplicas: 1,
    desiredReplicas: 1,
    ...over,
  };
}

describe("modelStatus", () => {
  it("calls a Ready model ready, with its replicas", () => {
    expect(modelStatus(model({ readyReplicas: 2, desiredReplicas: 2 }))).toEqual({
      label: "Ready",
      detail: "2 of 2 replicas ready",
      tone: "ready",
      callable: true,
    });
  });

  it("shows a starting model's progress and says it cannot be called", () => {
    const status = modelStatus(model({ phase: "Starting", readyReplicas: 0, desiredReplicas: 2 }));
    expect(status.label).toBe("Starting");
    expect(status.detail).toBe("0 of 2 replicas ready");
    expect(status.callable).toBe(false);
  });

  it("gives a provider no replica detail", () => {
    const status = modelStatus(
      model({
        passthrough: true,
        provider: "api.example.com",
        readyReplicas: 0,
        desiredReplicas: 0,
      }),
    );
    expect(status).toMatchObject({ label: "Ready", detail: "", callable: true });
  });

  it("marks Error as an error and a missing phase as no status", () => {
    expect(modelStatus(model({ phase: "Error" }))).toMatchObject({
      tone: "error",
      callable: false,
    });
    expect(modelStatus(model({ phase: "" }))).toMatchObject({
      label: "No status",
      tone: "unknown",
      callable: false,
    });
  });

  it("keeps a Degraded model callable but not ready", () => {
    expect(modelStatus(model({ phase: "Degraded" }))).toMatchObject({
      tone: "pending",
      callable: true,
    });
  });
});
