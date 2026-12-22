/** Format an ISO timestamp as a short, locale-aware date, or "—" if invalid. */
export function formatDate(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return "—";
  }
  return d.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
}

/**
 * A UTC date, such as a limit period's start or reset, as a short date in UTC,
 * so the first of the month never reads as the last day of the month before.
 * "-" if invalid.
 */
export function formatUtcDate(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return "-";
  }
  return d.toLocaleDateString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    timeZone: "UTC",
  });
}

/** Up to two uppercase initials derived from a name, falling back to email. */
export function userInitials(name?: string, email?: string): string {
  if (name) {
    const parts = name.trim().split(/\s+/).filter(Boolean);
    if (parts.length >= 2) {
      return (parts[0][0] + parts[1][0]).toUpperCase();
    }
    if (parts.length === 1) {
      return parts[0].slice(0, 2).toUpperCase();
    }
  }
  if (email) {
    return email.slice(0, 2).toUpperCase();
  }
  return "U";
}

/**
 * An amount string (a plain decimal such as "4.2" or "10.505") with exactly two
 * decimals, by string handling only so no amount ever passes through a float:
 * short fractions are padded, extra digits are cut (not rounded). Anything that
 * is not a plain non-negative decimal is returned unchanged.
 */
export function formatAmount(amount: string): string {
  const m = /^(\d+)(?:\.(\d*))?$/.exec(amount);
  if (!m) {
    return amount;
  }
  return `${m[1]}.${(m[2] ?? "").padEnd(2, "0").slice(0, 2)}`;
}

/**
 * Spend above zero and under a cent, to four places ("$0.0030"), or
 * "<$0.0001" below that, so no spend reads as free. The one rule for such
 * amounts: formatSpend and the usage pages' money() both show them this way.
 */
export function formatSubCent(usd: number): string {
  return usd < 0.0001 ? "<$0.0001" : `$${usd.toFixed(4)}`;
}

/**
 * A dollar amount for a spend breakdown: "$1.20", or formatSubCent's form for
 * a cost above zero that two decimals would show as $0.00.
 */
export function formatSpend(amount: string): string {
  const shown = formatAmount(amount);
  if (shown === "0.00" && /[1-9]/.test(amount)) {
    return formatSubCent(Number(amount));
  }
  return /^\d/.test(shown) ? `$${shown}` : shown;
}

/**
 * A key's last use as the key lists show it. `lastUsedAt` is the start of
 * the hour (last 48 hours) or of the UTC day of its last request, so recent
 * use reads to the hour and older use as a date. A key with none reads
 * "Never" when it was created within the span looked at, else "Not since"
 * that span's start. "Unknown" when OpenMeter could not be read.
 */
export function formatLastUsed(
  key: { lastUsedAt?: string | null; createdAt: string },
  lastUsed: { available: boolean; since: string | null },
  now = Date.now(),
): string {
  if (!lastUsed.available) {
    return "Unknown";
  }
  if (key.lastUsedAt) {
    const at = new Date(key.lastUsedAt).getTime();
    const hours = Math.floor((now - at) / 3_600_000);
    if (hours < 1) {
      return "This hour";
    }
    if (hours < 48) {
      return `${hours}h ago`;
    }
    return utcDay(key.lastUsedAt);
  }
  if (!lastUsed.since || new Date(key.createdAt) >= new Date(lastUsed.since)) {
    return "Never";
  }
  return `Not since ${utcDay(lastUsed.since)}`;
}

/** The UTC day of an ISO timestamp, as formatDate shows a date: usage is counted in UTC days. */
function utcDay(iso: string): string {
  return new Date(iso).toLocaleDateString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    timeZone: "UTC",
  });
}

/**
 * When a key expires, as the key lists show it: "Never", "Expired", "In 3h"
 * within a day, "In 5 days" within two weeks, else the date.
 */
export function formatExpiry(expiresAt: string | null | undefined, now = Date.now()): string {
  if (!expiresAt) {
    return "Never";
  }
  const ms = new Date(expiresAt).getTime() - now;
  if (ms <= 0) {
    return "Expired";
  }
  if (ms < 86_400_000) {
    return `In ${Math.max(1, Math.round(ms / 3_600_000))}h`;
  }
  const days = Math.round(ms / 86_400_000);
  if (days < 14) {
    return `In ${days} ${days === 1 ? "day" : "days"}`;
  }
  return formatDate(expiresAt);
}
