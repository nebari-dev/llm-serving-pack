import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useCheckerStatus } from "@/hooks/useCheckerStatus";
import { ApiError } from "@/lib/api";
import { failOpenText, formatSeconds, STALE_SPEND_SECONDS } from "@/lib/limits";
import type { CheckerReport, CheckerStatus } from "@/lib/types";

function sum(counts: Record<string, number> | null | undefined): number {
  return Object.values(counts ?? {}).reduce((a, b) => a + b, 0);
}

function formatTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime())
    ? "-"
    : d.toLocaleString(undefined, {
        month: "short",
        day: "numeric",
        hour: "numeric",
        minute: "2-digit",
      });
}

/**
 * Admin > Limits > Checker health: whether the limit checkers are answering,
 * how many calls they refused, and how many they let through unchecked.
 */
export function CheckerHealth() {
  const { data, isLoading, isError, error } = useCheckerStatus();

  if (isLoading) {
    return (
      <div className="flex flex-col gap-2" role="status" aria-label="Loading checker health">
        <Skeleton className="h-20 w-full" />
        <Skeleton className="h-32 w-full" />
      </div>
    );
  }
  if (isError || !data) {
    const notHere = error instanceof ApiError && error.status === 404;
    return (
      <p className="text-destructive-foreground text-sm" role="alert">
        {notHere
          ? "This install does not report checker health."
          : "Could not reach the limit checkers' status. Try again shortly."}
      </p>
    );
  }
  return <Report report={data} />;
}

function Report({ report }: { report: CheckerReport }) {
  const { pods, totals } = report;
  const silent = pods.filter((p) => p.status === null);
  const failOpens = sum(totals.failOpen);
  const stale = pods.filter(
    (p) =>
      p.status &&
      (p.status.spendAgeSeconds === null || p.status.spendAgeSeconds > STALE_SPEND_SECONDS),
  );
  const reasons = Object.entries(totals.failOpen).sort((a, b) => b[1] - a[1]);

  return (
    <section className="flex flex-col gap-6" aria-labelledby="checker-heading">
      <div className="flex flex-col gap-1">
        <h2 id="checker-heading" className="font-semibold text-foreground text-lg">
          Checker health
        </h2>
        <p className="text-muted-foreground text-sm">
          The limit checkers decide every model call. One that is down, slow or can't decide lets
          the call through unchecked. Counts reset when a checker restarts
          {totals.since ? `, so these cover the time since ${formatTime(totals.since)}` : ""}.
        </p>
      </div>

      {pods.length === 0 ? (
        <Alert variant="destructive">
          <AlertTitle>No limit checker is running</AlertTitle>
          <AlertDescription>
            Every model call goes through unchecked until a checker pod is ready.
          </AlertDescription>
        </Alert>
      ) : silent.length > 0 ? (
        <Alert variant="destructive">
          <AlertTitle>
            {silent.length} of {pods.length} checkers did not answer
          </AlertTitle>
          <AlertDescription>
            Their counts are missing below. Calls they handle may go through unchecked.
          </AlertDescription>
        </Alert>
      ) : null}
      {stale.length > 0 ? (
        <Alert variant="warning">
          <AlertTitle>
            Spend is stale on {stale.length === 1 ? "one checker" : `${stale.length} checkers`}
          </AlertTitle>
          <AlertDescription>
            A checker refuses calls by the spend it last read from OpenMeter. Spend not read for{" "}
            {formatSeconds(STALE_SPEND_SECONDS)} or more means people can go over their limit.
          </AlertDescription>
        </Alert>
      ) : null}

      <dl className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <Stat label="Calls checked" value={totals.checks} />
        <Stat label="Refused over a limit" value={totals.refusals} />
        <Stat label="Let through unchecked" value={failOpens} warn={failOpens > 0} />
      </dl>

      {reasons.length > 0 ? (
        <div className="flex flex-col gap-2">
          <h3 className="font-medium text-base">Why calls went through unchecked</h3>
          <Table aria-label="Unchecked calls by reason">
            <TableHeader>
              <TableRow>
                <TableHead>Reason</TableHead>
                <TableHead className="text-right">Calls</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {reasons.map(([reason, n]) => (
                <TableRow key={reason}>
                  <TableCell>{failOpenText(reason)}</TableCell>
                  <TableCell className="text-right tabular-nums">{n}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      ) : null}

      {pods.length > 0 ? (
        <div className="flex flex-col gap-2">
          <h3 className="font-medium text-base">Checkers</h3>
          <Table aria-label="Limit checker pods">
            <TableHeader>
              <TableRow>
                <TableHead>Pod</TableHead>
                <TableHead>Started</TableHead>
                <TableHead className="text-right">Checked</TableHead>
                <TableHead className="text-right">Refused</TableHead>
                <TableHead className="text-right">Unchecked</TableHead>
                <TableHead>Spend age</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {pods.map((p) =>
                p.status ? (
                  <PodRow key={p.address} status={p.status} />
                ) : (
                  <TableRow key={p.address}>
                    <TableCell className="font-mono text-xs">{p.address}</TableCell>
                    <TableCell colSpan={5}>
                      <Badge variant="destructive">Not answering</Badge>{" "}
                      <span className="text-muted-foreground text-sm">{p.error}</span>
                    </TableCell>
                  </TableRow>
                ),
              )}
            </TableBody>
          </Table>
        </div>
      ) : null}
    </section>
  );
}

function PodRow({ status }: { status: CheckerStatus }) {
  const age = status.spendAgeSeconds;
  return (
    <TableRow>
      <TableCell className="font-mono text-xs">{status.pod}</TableCell>
      <TableCell>{formatTime(status.startedAt)}</TableCell>
      <TableCell className="text-right tabular-nums">{status.checks}</TableCell>
      <TableCell className="text-right tabular-nums">{status.refusals}</TableCell>
      <TableCell className="text-right tabular-nums">{sum(status.failOpen)}</TableCell>
      <TableCell>
        {age === null ? (
          <Badge variant="destructive">Never loaded</Badge>
        ) : age > STALE_SPEND_SECONDS ? (
          <Badge variant="destructive">{formatSeconds(age)} old</Badge>
        ) : (
          `${formatSeconds(age)} ago`
        )}
      </TableCell>
    </TableRow>
  );
}

function Stat({ label, value, warn = false }: { label: string; value: number; warn?: boolean }) {
  return (
    <div className="flex flex-col gap-1 rounded-lg border border-border p-4">
      <dt className="text-muted-foreground text-sm">{label}</dt>
      <dd
        className={
          warn
            ? "font-semibold text-2xl text-warning-foreground tabular-nums"
            : "font-semibold text-2xl tabular-nums"
        }
      >
        {value.toLocaleString()}
      </dd>
    </div>
  );
}
