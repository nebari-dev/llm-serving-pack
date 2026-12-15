import { useQuery } from "@tanstack/react-query";

import { useAccess } from "@/hooks/useAccess";
import { api } from "@/lib/api";
import type { MyUsage } from "@/lib/types";

export const myUsageQueryKey = ["usage", "me"] as const;

/**
 * The caller's own spend this month (GET /api/usage/me). It asks only when
 * the install offers My usage; otherwise it stays idle and `data` is
 * undefined.
 */
export function useMyUsage() {
  const { myUsage } = useAccess();
  return useQuery({
    queryKey: myUsageQueryKey,
    queryFn: () => api.get<MyUsage>("/api/usage/me"),
    enabled: myUsage,
    retry: false,
  });
}
