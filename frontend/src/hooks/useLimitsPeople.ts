import { useQuery } from "@tanstack/react-query";

import { api } from "@/lib/api";
import type { PeopleSpend, PersonDetail } from "@/lib/types";

/** Everyone with spend this month or a personal limit (GET /api/limits/spend). Limits admins only. */
export function usePeopleSpend() {
  return useQuery({
    queryKey: ["limits", "spend"] as const,
    queryFn: () => api.get<PeopleSpend>("/api/limits/spend"),
  });
}

/** One person's spend, limit and why (GET /api/limits/spend/{subject}). Limits admins only. */
export function usePersonSpend(subject: string) {
  return useQuery({
    queryKey: ["limits", "spend", subject] as const,
    queryFn: () => api.get<PersonDetail>(`/api/limits/spend/${encodeURIComponent(subject)}`),
  });
}
