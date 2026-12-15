import { useQuery } from "@tanstack/react-query";

import { api } from "@/lib/api";
import type { CheckerReport } from "@/lib/types";

/**
 * Every limit checker pod's counts (GET /api/limits/checkers), read again
 * every 30 seconds while the page is open. Limits admins only.
 */
export function useCheckerStatus() {
  return useQuery({
    queryKey: ["limits", "checkers"] as const,
    queryFn: () => api.get<CheckerReport>("/api/limits/checkers"),
    refetchInterval: 30_000,
  });
}
