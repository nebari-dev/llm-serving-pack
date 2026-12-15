import { useState } from "react";
import { Link } from "react-router-dom";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { usePeopleSpend } from "@/hooks/useLimitsPeople";
import { formatSpend, formatUtcDate } from "@/lib/format";
import {
  byShareOfLimit,
  formatShare,
  isNearLimit,
  NEAR_LIMIT,
  personName,
  sourceText,
  usedShare,
} from "@/lib/limits";
import { personPath } from "@/lib/paths";
import type { PersonSpend } from "@/lib/types";
import { cn } from "@/lib/utils";

/** Admin > Limits > People: who is close to their limit this month, and who is over. */
export function LimitsPeople() {
  const { data, isLoading, isError } = usePeopleSpend();
  const [everyone, setEveryone] = useState(false);

  if (isLoading) {
    return (
      <div className="flex flex-col gap-2" role="status" aria-label="Loading people">
        <Skeleton className="h-6 w-64" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }
  if (isError || !data) {
    return (
      <p className="text-destructive-foreground text-sm" role="alert">
        Could not load spend. OpenMeter may be unreachable. Try again shortly.
      </p>
    );
  }

  const sorted = [...data.people].sort(byShareOfLimit);
  const near = sorted.filter(isNearLimit);
  const shown = everyone ? sorted : near;
  const pct = Math.round(NEAR_LIMIT * 100);

  return (
    <section className="flex flex-col gap-4" aria-labelledby="people-heading">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 id="people-heading" className="font-semibold text-foreground text-lg">
            {everyone ? "Everyone with spend this month" : "Near their limit"}
          </h2>
          <p className="text-muted-foreground text-sm">
            {everyone
              ? `Spend since ${formatUtcDate(data.periodStart)}, most of their limit first.`
              : `People who have spent ${pct}% or more of their limit since ${formatUtcDate(data.periodStart)}. Limits reset ${formatUtcDate(data.resetsAt)}.`}
          </p>
        </div>
        <Button variant="outline" size="sm" onClick={() => setEveryone(!everyone)}>
          {everyone ? "Show only near their limit" : `Show everyone (${sorted.length})`}
        </Button>
      </div>

      {shown.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          {everyone
            ? "No one has spent anything this month."
            : `No one has reached ${pct}% of their limit.`}
        </p>
      ) : (
        <PeopleTable people={shown} />
      )}
      <p className="text-muted-foreground text-xs">
        Refusals count the calls the limit checker refused this month. Limits follow the groups the
        key manager last saw on each person's token.
      </p>
    </section>
  );
}

function PeopleTable({ people }: { people: PersonSpend[] }) {
  return (
    <Table aria-label="People and their limits" className="table-fixed">
      <TableHeader>
        <TableRow>
          <TableHead className="w-[28%]">Person</TableHead>
          <TableHead className="w-[14%] text-right">Spent</TableHead>
          <TableHead className="w-[14%] text-right">Limit</TableHead>
          <TableHead className="w-[16%]">Used</TableHead>
          <TableHead className="w-[18%]">Limit from</TableHead>
          <TableHead className="w-[10%] text-right">Refusals</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {people.map((p) => (
          <TableRow key={p.subject}>
            <TableCell className="truncate">
              <Link
                className="font-medium underline-offset-2 hover:underline"
                to={personPath(p.subject)}
              >
                {personName(p)}
              </Link>
              {p.username ? (
                <span className="block truncate font-mono text-muted-foreground text-xs">
                  {p.subject}
                </span>
              ) : null}
            </TableCell>
            <TableCell className="text-right tabular-nums">{formatSpend(p.spent)}</TableCell>
            <TableCell className="text-right tabular-nums">
              {p.limit === null ? "No limit" : formatSpend(p.limit)}
            </TableCell>
            <TableCell>
              <UsedBar person={p} />
            </TableCell>
            <TableCell className="truncate">
              {sourceText(p.source, p.group)}
              {!p.recorded ? (
                <span className="block text-muted-foreground text-xs">Groups not recorded</span>
              ) : null}
            </TableCell>
            <TableCell className="text-right tabular-nums">
              {p.refusals === null ? "Unknown" : p.refusals}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** The share of the limit spent, as a number and a bar. */
function UsedBar({ person }: { person: PersonSpend }) {
  const share = usedShare(person);
  if (share === null) {
    return <span className="text-muted-foreground text-sm">No limit</span>;
  }
  return (
    <div className="flex items-center gap-2">
      <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted" aria-hidden="true">
        <div
          className={cn(
            "h-full rounded-full",
            person.over
              ? "bg-destructive-foreground"
              : share >= NEAR_LIMIT
                ? "bg-warning-foreground"
                : "bg-primary",
          )}
          style={{ width: `${Math.min(100, share * 100)}%` }}
        />
      </div>
      <span className="w-12 text-right text-sm tabular-nums">{formatShare(share)}</span>
      {person.over ? <Badge variant="destructive">Over</Badge> : null}
    </div>
  );
}
