import { ArrowLeft } from "lucide-react";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";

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
import { useAccess } from "@/hooks/useAccess";
import { useAdminKeys } from "@/hooks/useAdminKeys";
import { usePersonSpend } from "@/hooks/useLimitsPeople";
import { formatDate, formatExpiry, formatLastUsed, formatSpend, formatUtcDate } from "@/lib/format";
import { daysSince, formatShare, personName, sourceText, usedShare } from "@/lib/limits";
import type { PersonDetail } from "@/lib/types";

/** Admin > Limits > one person: their spend, the limit that applies and why, their groups, keys and refusals. */
export function LimitsPersonPage() {
  const { subject = "" } = useParams();
  const { data, isLoading, isError } = usePersonSpend(subject);

  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <Link
        to="/admin/limits?tab=people"
        className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
      >
        <ArrowLeft className="size-4" aria-hidden="true" /> People
      </Link>
      {isLoading ? (
        <div className="flex flex-col gap-4" role="status" aria-label="Loading person">
          <Skeleton className="h-8 w-64" />
          <Skeleton className="h-40 w-full" />
        </div>
      ) : isError || !data ? (
        <p className="text-destructive-foreground text-sm" role="alert">
          Could not load this person's spend. OpenMeter may be unreachable. Try again shortly.
        </p>
      ) : (
        <Detail person={data} />
      )}
    </div>
  );
}

function Detail({ person }: { person: PersonDetail }) {
  const share = usedShare(person);
  return (
    <>
      <header className="flex flex-col gap-1">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="font-semibold text-2xl tracking-tight">{personName(person)}</h1>
          {person.over ? <Badge variant="destructive">Over their limit</Badge> : null}
        </div>
        <p className="font-mono text-muted-foreground text-xs">{person.subject}</p>
      </header>

      <dl className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Stat label="Spent this month" value={formatSpend(person.spent)} />
        <Stat
          label="Limit"
          value={person.limit === null ? "No limit" : formatSpend(person.limit)}
          note={sourceText(person.source, person.group)}
        />
        <Stat
          label="Used"
          value={formatShare(share)}
          note={`Resets ${formatUtcDate(person.resetsAt)}`}
        />
        <Stat
          label="Refused this month"
          value={person.refusals === null ? "Unknown" : String(person.refusals)}
          note="Calls the limit checker refused"
        />
      </dl>

      <Section title="Why this limit">
        <WhyLimit person={person} />
      </Section>

      <Section title="Recorded groups">
        <Groups person={person} />
      </Section>

      <Keys subject={person.subject} />
    </>
  );
}

/**
 * Every stored limit that could apply, in the order the checker picks: a
 * personal limit first, else the highest of their groups', else the default.
 */
function WhyLimit({ person }: { person: PersonDetail }) {
  const amount = (limit: string | null) => (limit === null ? "No limit" : formatSpend(limit));
  const rows: { what: string; limit: string; applies: boolean }[] = [];
  rows.push({
    what: "Personal limit",
    limit: person.personalLimit ? amount(person.personalLimit.limit) : "Not set",
    applies: person.source === "person",
  });
  for (const g of person.groupLimits) {
    rows.push({
      what: `Group ${g.group}`,
      limit: amount(g.limit),
      applies: person.source === "group" && person.group === g.group,
    });
  }
  rows.push({
    what: "Default",
    limit: person.defaultLimit ? amount(person.defaultLimit.limit) : "Not set",
    applies: person.source === "default",
  });

  return (
    <div className="flex flex-col gap-2">
      <p className="text-muted-foreground text-sm">
        A personal limit wins. Without one, the highest limit among their groups applies. Without
        either, the default does.
        {person.groupLimits.length === 0 && person.recorded
          ? " None of their groups has a limit."
          : ""}
      </p>
      <Table aria-label="Limits that could apply">
        <TableHeader>
          <TableRow>
            <TableHead>Limit</TableHead>
            <TableHead className="text-right">Amount</TableHead>
            <TableHead className="w-32" />
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((r) => (
            <TableRow key={r.what}>
              <TableCell>{r.what}</TableCell>
              <TableCell className="text-right tabular-nums">{r.limit}</TableCell>
              <TableCell>{r.applies ? <Badge variant="secondary">Applies</Badge> : null}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {person.source === "none" ? (
        <p className="text-muted-foreground text-sm">
          No limit is set for them, so nothing caps their spend.
        </p>
      ) : null}
    </div>
  );
}

function Groups({ person }: { person: PersonDetail }) {
  if (!person.recorded || person.groupsRecordedAt === null) {
    return (
      <Alert variant="warning">
        <AlertTitle>No record of their groups</AlertTitle>
        <AlertDescription>
          The key manager records a person's groups when they sign in to it. Until then a group
          limit that applies to them can't be seen here, and the checker can't apply it to their API
          keys.
        </AlertDescription>
      </Alert>
    );
  }
  const days = daysSince(person.groupsRecordedAt);
  return (
    <div className="flex flex-col gap-2">
      <p className="text-muted-foreground text-sm">
        As their token last carried them, recorded {formatDate(person.groupsRecordedAt)} (
        {days === 0 ? "today" : days === 1 ? "1 day ago" : `${days} days ago`}). Calls with their
        API keys are limited by these groups.
      </p>
      {person.groups.length === 0 ? (
        <p className="text-sm">No groups.</p>
      ) : (
        <ul className="flex flex-wrap gap-2" aria-label="Groups">
          {person.groups.map((g) => (
            <li key={g}>
              <Badge variant="outline" className="font-mono">
                {g}
              </Badge>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** Their live API keys, for an admin who may see everyone's keys. */
function Keys({ subject }: { subject: string }) {
  const access = useAccess();
  if (!access.modelsAdmin) {
    return null;
  }
  return (
    <Section title="API keys">
      <KeysTable subject={subject} />
    </Section>
  );
}

function KeysTable({ subject }: { subject: string }) {
  const { data, isLoading, isError } = useAdminKeys();
  if (isLoading) {
    return <Skeleton className="h-20 w-full" />;
  }
  if (isError || !data) {
    return <p className="text-destructive-foreground text-sm">Could not load API keys.</p>;
  }
  const keys = data.keys.filter((k) => (k.creatorSubject || k.inferredSubject) === subject);
  if (keys.length === 0) {
    return <p className="text-muted-foreground text-sm">No live API keys.</p>;
  }
  return (
    <Table aria-label="Their API keys">
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>Model</TableHead>
          <TableHead>Created</TableHead>
          {data.lastUsed ? <TableHead>Last used</TableHead> : null}
          <TableHead>Expires</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {keys.map((k) => (
          <TableRow key={`${k.namespace}/${k.modelName}/${k.clientId}`}>
            <TableCell>
              {k.description || "No name"}
              <span className="block font-mono text-muted-foreground text-xs">{k.clientId}</span>
            </TableCell>
            <TableCell>{k.modelName}</TableCell>
            <TableCell>{formatDate(k.createdAt)}</TableCell>
            {data.lastUsed ? <TableCell>{formatLastUsed(k, data.lastUsed)}</TableCell> : null}
            <TableCell>{formatExpiry(k.expiresAt)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <h2 className="font-semibold text-foreground text-lg">{title}</h2>
      {children}
    </section>
  );
}

function Stat({ label, value, note }: { label: string; value: string; note?: string }) {
  return (
    <div className="flex flex-col gap-1 rounded-lg border border-border p-4">
      <dt className="text-muted-foreground text-sm">{label}</dt>
      <dd className="font-semibold text-2xl tabular-nums">{value}</dd>
      {note ? <dd className="text-muted-foreground text-xs">{note}</dd> : null}
    </div>
  );
}
