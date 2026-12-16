import { describe, expect, it } from "vitest";

import { toModel } from "@/hooks/useModels";
import type { RawModelInfo } from "@/lib/types";

const served: RawModelInfo = {
  Name: "llama",
  Namespace: "llm-serving",
  ModelName: "meta/llama",
  Public: false,
  Groups: ["llm"],
  Passthrough: false,
  Provider: "",
  Models: ["meta/llama"],
  Phase: "Starting",
  ReadyReplicas: 1,
  DesiredReplicas: 2,
};

describe("toModel", () => {
  it("keeps every field of a served model", () => {
    expect(toModel(served)).toEqual({
      name: "llama",
      namespace: "llm-serving",
      modelIds: ["meta/llama"],
      passthrough: false,
      provider: "",
      public: false,
      groups: ["llm"],
      phase: "Starting",
      readyReplicas: 1,
      desiredReplicas: 2,
    });
  });

  it("keeps every field of a provider", () => {
    expect(
      toModel({
        Name: "openrouter",
        Namespace: "llm-serving",
        ModelName: "openrouter.ai",
        Public: true,
        Groups: null,
        Passthrough: true,
        Provider: "openrouter.ai",
        Models: ["openai/gpt-4o", "anthropic/claude"],
        Phase: "Ready",
        ReadyReplicas: 0,
        DesiredReplicas: 0,
      }),
    ).toEqual({
      name: "openrouter",
      namespace: "llm-serving",
      modelIds: ["openai/gpt-4o", "anthropic/claude"],
      passthrough: true,
      provider: "openrouter.ai",
      public: true,
      groups: [],
      phase: "Ready",
      readyReplicas: 0,
      desiredReplicas: 0,
    });
  });

  it("reads an entry from a key manager with no readiness fields as no status", () => {
    const { Models, Phase, ReadyReplicas, DesiredReplicas, ...old } = served;
    expect(toModel(old)).toMatchObject({
      modelIds: ["meta/llama"],
      phase: "",
      readyReplicas: 0,
      desiredReplicas: 0,
    });
  });

  it("does not use a provider's hostname as a model id", () => {
    expect(
      toModel({ ...served, Passthrough: true, ModelName: "openrouter.ai", Models: null }).modelIds,
    ).toEqual([]);
  });

  it("reads a phase it does not know as no status", () => {
    expect(toModel({ ...served, Phase: "Hibernating" }).phase).toBe("");
  });
});
