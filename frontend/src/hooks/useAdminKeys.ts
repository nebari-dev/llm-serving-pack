import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiKeysQueryKey, keyPath } from "@/hooks/useApiKeys";
import { api } from "@/lib/api";
import type { AdminKeysResponse, ApiKey } from "@/lib/types";

export const adminKeysQueryKey = ["admin", "keys"] as const;

/** Every live key with its last use and its owner's last sign-in (GET /api/admin/keys). Admins only. */
export function useAdminKeys() {
  return useQuery({
    queryKey: adminKeysQueryKey,
    queryFn: async () => {
      const data = await api.get<AdminKeysResponse>("/api/admin/keys");
      return { ...data, keys: data.keys ?? [] };
    },
  });
}

/** An admin revokes anyone's key (DELETE /api/admin/keys/{namespace}/{model}/{clientId}). */
export function useAdminRevokeKey() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (key: Pick<ApiKey, "namespace" | "modelName" | "clientId">) =>
      api.delete(keyPath("/api/admin/keys", key)),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: adminKeysQueryKey });
      // The admin's own list too, in case it was their key.
      queryClient.invalidateQueries({ queryKey: apiKeysQueryKey });
    },
  });
}
