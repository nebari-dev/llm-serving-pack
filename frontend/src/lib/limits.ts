import type { LimitSource, PersonSpend } from "@/lib/types";

/** How close to their limit a person must be to show as "near" it. */
export const NEAR_LIMIT = 0.8;

/**
 * The share of their limit a person has spent: 1 or more at or over it. Null
 * with no limit. A limit of 0 is reached at once, as the checker treats it.
 */
export function usedShare(p: Pick<PersonSpend, "spent" | "limit">): number | null {
  if (p.limit === null) {
    return null;
  }
  const limit = Number(p.limit);
  const spent = Number(p.spent);
  if (!Number.isFinite(limit) || !Number.isFinite(spent)) {
    return null;
  }
  return limit <= 0 ? 1 : spent / limit;
}

/** Over their limit, or within NEAR_LIMIT of it. */
export function isNearLimit(p: PersonSpend): boolean {
  const share = usedShare(p);
  return p.over || (share !== null && share >= NEAR_LIMIT);
}

/** Most of their limit spent first; people with no limit last, by spend. */
export function byShareOfLimit(a: PersonSpend, b: PersonSpend): number {
  const sa = usedShare(a);
  const sb = usedShare(b);
  if (sa !== null && sb !== null && sa !== sb) {
    return sb - sa;
  }
  if (sa === null && sb !== null) {
    return 1;
  }
  if (sb === null && sa !== null) {
    return -1;
  }
  return Number(b.spent) - Number(a.spent);
}

/** A whole percentage of the limit spent, capped for display: "85%", ">999%". */
export function formatShare(share: number | null): string {
  if (share === null) {
    return "No limit";
  }
  const pct = Math.floor(share * 100);
  return pct > 999 ? ">999%" : `${pct}%`;
}

/** Where a person's limit comes from, in words. */
export function sourceText(source: LimitSource, group: string): string {
  switch (source) {
    case "person":
      return "Personal limit";
    case "group":
      return `Group ${group}`;
    case "default":
      return "Default";
    default:
      return "No limit set";
  }
}

/** A person's name as the pages show it: their username, else their subject. */
export function personName(p: Pick<PersonSpend, "username" | "subject">): string {
  return p.username || p.subject;
}

/** The checker's fail-open reasons (llm.limit.fail_open), in words. */
const failOpenReasons: Record<string, string> = {
  no_route: "No route name from the gateway",
  no_subject: "No caller identity on the call",
  owner_lookup: "API key owner lookup failed",
  limits: "Limits could not be read",
  spend_not_loaded: "Spend not loaded yet",
};

export function failOpenText(reason: string): string {
  return failOpenReasons[reason] ?? reason;
}

/** Spend older than this reads as stale: several missed refreshes at the default 30s. */
export const STALE_SPEND_SECONDS = 300;

/** A duration in seconds as "45s", "12m" or "3h". */
export function formatSeconds(seconds: number): string {
  if (seconds < 60) {
    return `${Math.floor(seconds)}s`;
  }
  if (seconds < 3600) {
    return `${Math.floor(seconds / 60)}m`;
  }
  return `${Math.floor(seconds / 3600)}h`;
}

/** Whole days since an ISO time, at least 0. */
export function daysSince(iso: string, now = Date.now()): number {
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) {
    return 0;
  }
  return Math.max(0, Math.floor((now - t) / 86_400_000));
}
