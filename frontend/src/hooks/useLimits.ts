import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { ApiError, api } from "@/lib/api";
import type { DefaultLimit, GroupLimit, LimitsList, PersonLimit } from "@/lib/types";
import { myLimitQueryKey } from "./useMyLimit";

export const limitsQueryKey = ["limits", "all"] as const;

/**
 * Every stored limit (GET /api/limits), admins only. Resolves to null when
 * limits are off (404) or the caller is not an admin (403), so the page can
 * hide itself instead of showing an error.
 */
export function useLimits(enabled = true) {
  return useQuery({
    queryKey: limitsQueryKey,
    enabled,
    retry: false,
    queryFn: async (): Promise<LimitsList | null> => {
      try {
        return await api.get<LimitsList>("/api/limits");
      } catch (err) {
        if (err instanceof ApiError && (err.status === 404 || err.status === 403)) {
          return null;
        }
        throw err;
      }
    },
  });
}

/** Which entry a save or removal targets. */
export type LimitTarget =
  | { kind: "default" }
  | { kind: "group"; group: string }
  | { kind: "person"; subject: string; name?: string };

/** A new amount: a plain decimal string, or null for "no limit". */
export interface SaveLimitInput {
  target: LimitTarget;
  limit: string | null;
}

function useRefresh() {
  const queryClient = useQueryClient();
  return () => {
    queryClient.invalidateQueries({ queryKey: limitsQueryKey });
    queryClient.invalidateQueries({ queryKey: myLimitQueryKey });
  };
}

/** Set a default, group or personal limit (PUT /api/limits/{default,groups,people}). */
export function useSaveLimit() {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: ({ target, limit }: SaveLimitInput) => {
      switch (target.kind) {
        case "default":
          return api.put<DefaultLimit>("/api/limits/default", { limit });
        case "group":
          return api.put<GroupLimit>("/api/limits/groups", { group: target.group, limit });
        case "person":
          return api.put<PersonLimit>("/api/limits/people", {
            subject: target.subject,
            limit,
            ...(target.name ? { name: target.name } : {}),
          });
      }
    },
    onSuccess: refresh,
  });
}

/** Remove a default, group or personal limit (DELETE ?group= / ?subject=). */
export function useRemoveLimit() {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: (target: LimitTarget) => {
      switch (target.kind) {
        case "default":
          return api.delete("/api/limits/default");
        case "group":
          return api.delete(`/api/limits/groups?group=${encodeURIComponent(target.group)}`);
        case "person":
          return api.delete(`/api/limits/people?subject=${encodeURIComponent(target.subject)}`);
      }
    },
    onSuccess: refresh,
  });
}
