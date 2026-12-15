import { useQuery } from "@tanstack/react-query";

import { api } from "@/lib/api";
import type { Model, ModelPhase, RawModelInfo } from "@/lib/types";

export const modelsQueryKey = ["models"] as const;

const PHASES: readonly ModelPhase[] = [
  "Pending",
  "Downloading",
  "Starting",
  "Ready",
  "Degraded",
  "Error",
];

/**
 * A phase this build does not know is shown as no status, not as ready: the
 * UI must never call a model ready on a value it cannot read.
 */
export function toPhase(raw: string | undefined): ModelPhase {
  return PHASES.find((phase) => phase === raw) ?? "";
}

/** One entry of GET /api/models as the {@link Model} the UI uses. */
export function toModel(raw: RawModelInfo): Model {
  return {
    name: raw.Name,
    namespace: raw.Namespace,
    // An entry with no ids listed is an LLMModel from a key manager that
    // predates `Models`; its one id is `ModelName`. A provider has no such
    // fallback: its `ModelName` is a hostname.
    modelIds: raw.Models?.length ? raw.Models : raw.Passthrough ? [] : [raw.ModelName],
    passthrough: raw.Passthrough,
    provider: raw.Provider,
    public: raw.Public,
    groups: raw.Groups ?? [],
    phase: toPhase(raw.Phase),
    readyReplicas: raw.ReadyReplicas ?? 0,
    desiredReplicas: raw.DesiredReplicas ?? 0,
  };
}

/**
 * Models the user may create keys for (GET /api/models), normalized from the
 * PascalCase Go struct shape into the camelCase {@link Model} the UI uses.
 */
export function useModels() {
  return useQuery({
    queryKey: modelsQueryKey,
    queryFn: async (): Promise<Model[]> => {
      const data = await api.get<{ models: RawModelInfo[] | null }>("/api/models");
      return (data.models ?? []).map(toModel);
    },
  });
}
