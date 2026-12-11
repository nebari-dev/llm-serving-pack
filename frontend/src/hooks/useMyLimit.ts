import { useQuery } from "@tanstack/react-query";

import { ApiError, api } from "@/lib/api";
import type { MyLimit } from "@/lib/types";

export const myLimitQueryKey = ["limits", "me"] as const;

/**
 * The caller's spend and effective limit (GET /api/limits/me). Resolves to
 * null when limits are off (the route answers 404), so the card can hide
 * itself instead of showing an error.
 */
export function useMyLimit() {
  return useQuery({
    queryKey: myLimitQueryKey,
    retry: false,
    queryFn: async (): Promise<MyLimit | null> => {
      try {
        return await api.get<MyLimit>("/api/limits/me");
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) {
          return null;
        }
        throw err;
      }
    },
  });
}
