import { useMyLimit } from "@/hooks/useMyLimit";
import { ApiError } from "@/lib/api";
import { formatAmount } from "@/lib/format";
import type { LimitSource } from "@/lib/types";
import { cn } from "@/lib/utils";

// The period is a calendar month in UTC, so the reset date is shown in UTC: in
// the browser's zone, 2027-01-01T00:00:00Z reads as Dec 31 west of Greenwich.
function formatResetDate(iso: string): string {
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

function sourceText(source: LimitSource, group: string): string {
  switch (source) {
    case "person":
      return "Set for you";
    case "group":
      return group ? `From group ${group}` : "From your group";
    case "default":
      return "Default limit";
    default:
      return "None set";
  }
}

/** The caller's spend this month, limit, where it comes from and the reset date. */
export function LimitCard({ className }: { className?: string }) {
  const { data, isLoading, isError, error } = useMyLimit();

  // Nothing while loading: with limits off the route answers 404 and the card
  // never appears, so a "Loading" flash would show on every default install.
  if (isLoading || (!isError && !data)) {
    return null;
  }

  return (
    <section className={cn("flex flex-col gap-4", className)}>
      <h2 className="font-semibold text-foreground text-lg">My spend limit</h2>
      {isError ? (
        <p className="py-2 text-destructive-foreground text-sm" role="alert">
          {error instanceof ApiError && error.status === 503
            ? "Spend is unavailable right now. Try again shortly."
            : "Could not load your limit. Try again shortly."}
        </p>
      ) : data ? (
        <>
          <dl className="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <div>
              <dt className="text-muted-foreground text-sm">Spent this month</dt>
              <dd className="font-semibold text-foreground text-xl">${formatAmount(data.spent)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-sm">Limit</dt>
              <dd className="font-semibold text-foreground text-xl">
                {data.limit === null ? "No limit" : `$${formatAmount(data.limit)}`}
              </dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-sm">Source</dt>
              <dd className="text-foreground text-sm">{sourceText(data.source, data.group)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-sm">Resets</dt>
              <dd className="text-foreground text-sm">{formatResetDate(data.resetsAt)}</dd>
            </div>
          </dl>
          {data.over ? (
            <p className="text-destructive-foreground text-sm" role="status">
              You have reached your limit. Requests are refused until it resets.
            </p>
          ) : null}
        </>
      ) : null}
    </section>
  );
}
