import { vi } from "vitest";

import type { ApiKey, RawModelInfo } from "@/lib/types";

/** A served model as GET /api/models returns it. */
export function rawModel(over: Partial<RawModelInfo> = {}): RawModelInfo {
  return {
    Name: "llama",
    Namespace: "ns",
    ModelName: "llama",
    Public: true,
    Groups: null,
    Passthrough: false,
    Provider: "",
    Models: ["meta/llama-3"],
    Phase: "Ready",
    ReadyReplicas: 1,
    DesiredReplicas: 1,
    ...over,
  };
}

export function apiKey(over: Partial<ApiKey> = {}): ApiKey {
  return {
    clientId: "user-jane-1",
    creator: "jane",
    description: "Notebook",
    createdAt: "2026-01-02T00:00:00Z",
    modelName: "llama",
    namespace: "ns",
    ...over,
  };
}

/** Stubs fetch with the models and keys the key manager would return. */
export function stubApi(models: RawModelInfo[], keys: ApiKey[]) {
  const json = (body: unknown) =>
    Promise.resolve({ ok: true, status: 200, json: async () => body, text: async () => "" });
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string, init?: RequestInit) => {
      if (input.startsWith("/api/models")) {
        return json({ models });
      }
      if (init?.method === "POST") {
        return json({ clientId: "user-jane-9", apiKey: "sk-test" });
      }
      return json({ keys });
    }),
  );
}
