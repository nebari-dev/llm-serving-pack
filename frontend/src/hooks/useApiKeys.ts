import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { api } from "@/lib/api";
import type { ApiKey, CreateKeyInput, CreateKeyResult, KeysResponse, LastUsed } from "@/lib/types";

export const apiKeysQueryKey = ["keys"] as const;

const getKeys = () => api.get<KeysResponse>("/api/keys");

/** The current user's API keys (GET /api/keys). */
export function useApiKeys() {
  return useQuery({
    queryKey: apiKeysQueryKey,
    queryFn: getKeys,
    select: (data) => data.keys ?? [],
  });
}

/**
 * Whether the keys' `lastUsedAt` can be shown, from the same read as
 * {@link useApiKeys}: null when last use is not tracked.
 */
export function useKeysLastUsed() {
  return useQuery({
    queryKey: apiKeysQueryKey,
    queryFn: getKeys,
    select: (data): LastUsed => data.lastUsed ?? null,
  });
}

/** Rename one of the current user's keys (PATCH /api/keys/{namespace}/{model}/{clientId}). */
export function useRenameKey() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({
      key,
      description,
    }: {
      key: Pick<ApiKey, "namespace" | "modelName" | "clientId">;
      description: string;
    }) => api.patch<ApiKey>(keyPath("/api/keys", key), { description }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: apiKeysQueryKey });
    },
  });
}

/** A key's path under base: base/{namespace}/{model}/{clientId}. */
export function keyPath(base: string, key: Pick<ApiKey, "namespace" | "modelName" | "clientId">) {
  return `${base}/${encodeURIComponent(key.namespace)}/${encodeURIComponent(
    key.modelName,
  )}/${encodeURIComponent(key.clientId)}`;
}

/** Create a new API key (POST /api/keys). */
export function useCreateKey() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: CreateKeyInput) => api.post<CreateKeyResult>("/api/keys", input),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: apiKeysQueryKey });
    },
  });
}

/** Revoke an API key (DELETE /api/keys/{namespace}/{model}/{clientId}). */
export function useRevokeKey() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (key: Pick<ApiKey, "namespace" | "modelName" | "clientId">) =>
      api.delete(keyPath("/api/keys", key)),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: apiKeysQueryKey });
    },
  });
}
