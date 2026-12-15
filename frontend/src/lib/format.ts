/** Format an ISO timestamp as a short, locale-aware date, or "—" if invalid. */
export function formatDate(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return "—";
  }
  return d.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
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
 * A dollar amount for a spend breakdown: "$1.20", or "<$0.01" for a cost
 * above zero that two decimals would show as $0.00, so no spend reads as
 * free.
 */
export function formatSpend(amount: string): string {
  const shown = formatAmount(amount);
  if (shown === "0.00" && /[1-9]/.test(amount)) {
    return "<$0.01";
  }
  return /^\d/.test(shown) ? `$${shown}` : shown;
}
