import { useMyLimit } from "@/hooks/useMyLimit";
import { ApiError } from "@/lib/api";
import { formatDate } from "@/lib/format";
import type { LimitSource } from "@/lib/types";
import { cn } from "@/lib/utils";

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

  // Limits are off: the route answers 404 and the hook resolves to null.
  if (!isLoading && !isError && !data) {
    return null;
  }

  return (
    <section className={cn("flex flex-col gap-4", className)}>
      <h2 className="font-semibold text-foreground text-lg">My spend limit</h2>
      {isLoading ? (
        <p className="py-2 text-muted-foreground text-sm">Loading limit…</p>
      ) : isError ? (
        <p className="py-2 text-destructive-foreground text-sm" role="alert">
          {error instanceof ApiError && error.status === 503
            ? "Spend is unavailable right now. Try again shortly."
            : `Failed to load limit: ${error instanceof Error ? error.message : "unknown error"}`}
        </p>
      ) : data ? (
        <>
          <dl className="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <div>
              <dt className="text-muted-foreground text-sm">Spent this month</dt>
              <dd className="font-semibold text-foreground text-xl">${data.spent}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-sm">Limit</dt>
              <dd className="font-semibold text-foreground text-xl">
                {data.limit === null ? "No limit" : `$${data.limit}`}
              </dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-sm">Source</dt>
              <dd className="text-foreground text-sm">{sourceText(data.source, data.group)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-sm">Resets</dt>
              <dd className="text-foreground text-sm">{formatDate(data.resetsAt)}</dd>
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
