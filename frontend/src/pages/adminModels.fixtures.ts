import { vi } from "vitest";

import type { RawModelHealth } from "@/lib/types";

/** A served model as GET /api/admin/models returns it. */
export function rawHealth(over: Partial<RawModelHealth> = {}): RawModelHealth {
  return {
    kind: "LLMModel",
    namespace: "ns",
    name: "llama",
    modelIds: ["meta/llama-3"],
    provider: "",
    public: true,
    groups: null,
    phase: "Ready",
    readyReplicas: 1,
    desiredReplicas: 1,
    modelSize: "15Gi",
    generation: 2,
    observedGeneration: 2,
    createdAt: "2026-12-01T10:00:00Z",
    conditions: [
      {
        type: "ExternalEndpointReady",
        status: "True",
        reason: "Applied",
        message: "",
        lastTransitionTime: "2026-12-01T10:05:00Z",
      },
    ],
    ...over,
  };
}

/** Stubs fetch so GET /api/admin/models answers with models, or with status when given. */
export function stubAdminApi(models: RawModelHealth[], status = 200) {
  vi.stubGlobal(
    "fetch",
    vi.fn(() =>
      Promise.resolve({
        ok: status < 400,
        status,
        json: async () => ({ models }),
        text: async () => (status < 400 ? "" : "forbidden: not an admin"),
      }),
    ),
  );
}
