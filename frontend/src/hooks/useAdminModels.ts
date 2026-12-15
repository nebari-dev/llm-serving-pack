import { useQuery } from "@tanstack/react-query";

import { toPhase } from "@/hooks/useModels";
import { api } from "@/lib/api";
import type { ModelHealth, RawModelHealth } from "@/lib/types";

export const adminModelsQueryKey = ["admin", "models"] as const;

/** How often the page reads again: the key manager's own resync interval. */
const REFRESH_MS = 30_000;

/** One entry of GET /api/admin/models as the {@link ModelHealth} the UI uses. */
export function toModelHealth(raw: RawModelHealth): ModelHealth {
  const passthrough = raw.kind === "PassthroughModel";
  return {
    kind: passthrough ? "PassthroughModel" : "LLMModel",
    name: raw.name,
    namespace: raw.namespace,
    modelIds: raw.modelIds ?? [],
    passthrough,
    provider: raw.provider,
    public: raw.public,
    groups: raw.groups ?? [],
    phase: toPhase(raw.phase),
    readyReplicas: raw.readyReplicas ?? 0,
    desiredReplicas: raw.desiredReplicas ?? 0,
    modelSize: raw.modelSize ?? "",
    generation: raw.generation ?? 0,
    observedGeneration: raw.observedGeneration ?? 0,
    createdAt: raw.createdAt ?? null,
    conditions: raw.conditions ?? [],
  };
}

/** Every model with its health (GET /api/admin/models). Admins only: anyone else gets 403. */
export function useAdminModels() {
  return useQuery({
    queryKey: adminModelsQueryKey,
    queryFn: async (): Promise<ModelHealth[]> => {
      const data = await api.get<{ models: RawModelHealth[] | null }>("/api/admin/models");
      return (data.models ?? []).map(toModelHealth);
    },
    refetchInterval: REFRESH_MS,
  });
}
