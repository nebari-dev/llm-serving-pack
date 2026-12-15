import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { LimitCard } from "@/components/LimitCard";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useAccess } from "@/hooks/useAccess";
import { useMyUsage } from "@/hooks/useMyUsage";
import { ApiError } from "@/lib/api";
import { formatSpend } from "@/lib/format";
import { modelPath } from "@/lib/paths";
import type { MyUsage } from "@/lib/types";

// The period is a calendar month in UTC, as the limit's is.
function monthOf(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime())
    ? "This month"
    : d.toLocaleDateString(undefined, { month: "long", year: "numeric", timeZone: "UTC" });
}

/** My usage: what the signed-in person has spent this month, and on what. */
export function MyUsagePage() {
  const { limits } = useAccess();
  const { data, isLoading, isError, error } = useMyUsage();

  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl tracking-tight">My usage</h1>
        <p className="text-muted-foreground text-sm">
          {data ? monthOf(data.periodStart) : "This month"}, as the platform prices it. Only you see
          these numbers.
        </p>
      </header>

      {limits ? (
        <LimitCard />
      ) : data ? (
        <section className="flex flex-col gap-1">
          <h2 className="text-muted-foreground text-sm">Spent this month</h2>
          <p className="font-semibold text-2xl">{formatSpend(data.total)}</p>
        </section>
      ) : null}

      {isLoading ? (
        <div role="status" aria-label="Loading usage" className="flex flex-col gap-2">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-10 w-full" />
          ))}
        </div>
      ) : isError ? (
        <p className="text-destructive-foreground text-sm" role="alert">
          {error instanceof ApiError && error.status === 503
            ? "Spend is unavailable right now. Try again shortly."
            : "Could not load your usage. Try again shortly."}
        </p>
      ) : data ? (
        <Breakdown usage={data} />
      ) : null}
    </div>
  );
}

function Breakdown({ usage }: { usage: MyUsage }) {
  if (usage.byModel.length === 0) {
    return (
      <div className="flex flex-col gap-1 rounded-md border border-border border-dashed p-8 text-center">
        <p className="font-medium text-sm">No spend this month.</p>
        <p className="text-muted-foreground text-sm">
          Calls you make with your keys show up here within a few minutes.
        </p>
      </div>
    );
  }

  return (
    <>
      <SpendTable
        title="By model"
        nameHeader="Model ID"
        rows={usage.byModel.map((r) => ({
          id: r.model,
          name: r.model ? <span className="font-mono text-xs">{r.model}</span> : "Not recorded",
          spent: r.spent,
        }))}
      />
      <SpendTable
        title="By API key"
        nameHeader="Key"
        rows={usage.byKey.map((r) => ({
          id: r.clientId,
          name: <KeyName row={r} />,
          spent: r.spent,
        }))}
      />
      {usage.byAgent ? (
        <SpendTable
          title="By agent"
          nameHeader="Agent"
          rows={usage.byAgent.map((r) => ({
            id: r.agent,
            name: r.agent || "Untagged calls",
            spent: r.spent,
          }))}
        />
      ) : null}
    </>
  );
}

function KeyName({ row }: { row: MyUsage["byKey"][number] }) {
  if (!row.clientId) {
    return <span>Signed-in calls (no key)</span>;
  }
  return (
    <div className="flex flex-col">
      <span>{row.description || (row.modelName ? "No description" : "Revoked key")}</span>
      <span className="font-mono text-muted-foreground text-xs">
        {row.clientId}
        {row.modelName ? (
          <>
            {" · "}
            <Link
              to={modelPath({ namespace: row.namespace, name: row.modelName })}
              className="font-sans text-primary underline-offset-2 hover:underline"
            >
              {row.modelName}
            </Link>
          </>
        ) : null}
      </span>
    </div>
  );
}

function SpendTable({
  title,
  nameHeader,
  rows,
}: {
  title: string;
  nameHeader: string;
  rows: { id: string; name: ReactNode; spent: string }[];
}) {
  const id = `spend-${title.toLowerCase().replace(/\s+/g, "-")}`;
  return (
    <section aria-labelledby={id} className="flex flex-col gap-2">
      <h2 id={id} className="font-semibold text-lg">
        {title}
      </h2>
      <Table aria-label={title}>
        <TableHeader>
          <TableRow>
            <TableHead>{nameHeader}</TableHead>
            <TableHead className="text-right">Spent</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((r) => (
            <TableRow key={r.id || "(none)"}>
              <TableCell>{r.name}</TableCell>
              <TableCell className="text-right tabular-nums">{formatSpend(r.spent)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </section>
  );
}
