import { type FormEvent, useState } from "react";
import { getAppConfig } from "@/app/config";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useCurrentUser } from "@/hooks/useCurrentUser";
import { type LimitTarget, useLimits, useRemoveLimit, useSaveLimit } from "@/hooks/useLimits";
import { ApiError } from "@/lib/api";
import { cn } from "@/lib/utils";

const DEFAULT_ADMIN_GROUPS = ["llm-usage-admins"];

// The server compares groups after normalising both sides in the install's
// group form. The page does not know the form, so it matches if the names are
// equal as written or equal in path form (/org/team: empty segments dropped,
// one leading slash), which covers both forms; the server still decides.
function asPath(group: string): string {
  const segs = group
    .trim()
    .split("/")
    .filter((s) => s !== "");
  return segs.length === 0 ? "" : `/${segs.join("/")}`;
}

export function sameGroup(a: string, b: string): boolean {
  return a.trim() === b.trim() || (asPath(a) !== "" && asPath(a) === asPath(b));
}

function errorText(err: unknown): string {
  if (err instanceof ApiError) {
    return err.body || err.message;
  }
  return err instanceof Error ? err.message : "unknown error";
}

function amountText(limit: string | null): string {
  return limit === null ? "No limit" : `$${limit}`;
}

/** The set form for one kind of entry: key fields, an amount, Save and No limit. */
function SetForm({
  label,
  fields,
  buildTarget,
}: {
  label: string;
  fields: { name: string; label: string }[];
  buildTarget: (values: Record<string, string>) => LimitTarget;
}) {
  const save = useSaveLimit();
  const [values, setValues] = useState<Record<string, string>>({});
  const [amount, setAmount] = useState("");

  function submit(limit: string | null) {
    save.mutate(
      { target: buildTarget(values), limit },
      {
        onSuccess: () => {
          setValues({});
          setAmount("");
        },
      },
    );
  }

  function onSubmit(event: FormEvent) {
    event.preventDefault();
    submit(amount.trim());
  }

  return (
    <form className="flex flex-wrap items-end gap-2" onSubmit={onSubmit} aria-label={label}>
      {fields.map((f) => (
        <div key={f.name} className="flex min-w-48 flex-col gap-1">
          <Input
            aria-label={f.label}
            placeholder={f.label}
            value={values[f.name] ?? ""}
            onChange={(e) => setValues({ ...values, [f.name]: e.target.value })}
          />
        </div>
      ))}
      <div className="flex w-36 flex-col gap-1">
        <Input
          aria-label={`${label} amount in USD`}
          placeholder="Amount (USD)"
          inputMode="decimal"
          value={amount}
          onChange={(e) => setAmount(e.target.value)}
        />
      </div>
      <Button render={<button type="submit" />} disabled={save.isPending}>
        Save
      </Button>
      <Button
        type="button"
        variant="outline"
        disabled={save.isPending}
        onClick={() => submit(null)}
      >
        Set no limit
      </Button>
      {save.isError ? (
        <p className="basis-full text-destructive-foreground text-sm" role="alert">
          {errorText(save.error)}
        </p>
      ) : null}
    </form>
  );
}

function RemoveButton({ target, what }: { target: LimitTarget; what: string }) {
  const remove = useRemoveLimit();
  return (
    <>
      <Button
        variant="ghost"
        size="sm"
        aria-label={`Remove limit for ${what}`}
        disabled={remove.isPending}
        onClick={() => remove.mutate(target)}
      >
        Remove
      </Button>
      {remove.isError ? (
        <span className="text-destructive-foreground text-xs" role="alert">
          {errorText(remove.error)}
        </span>
      ) : null}
    </>
  );
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-3">
      <h3 className="font-medium text-base text-foreground">{title}</h3>
      {children}
    </div>
  );
}

/** Admin page for the default, group and personal limits. Hidden for everyone else. */
export function LimitsAdmin({ className }: { className?: string }) {
  const { data: me } = useCurrentUser();
  const adminGroups = getAppConfig()?.limitsAdminGroups ?? DEFAULT_ADMIN_GROUPS;
  const isAdmin = (me?.groups ?? []).some((g) => adminGroups.some((a) => sameGroup(g, a)));
  const { data, isLoading, isError, error } = useLimits(isAdmin);

  if (!isAdmin) {
    return null;
  }
  // Limits off (404) or not an admin after all (403): the hook resolves to null.
  if (!isLoading && !isError && !data) {
    return null;
  }

  const groups = data?.groups ?? [];
  const people = data?.people ?? [];

  return (
    <section className={cn("flex flex-col gap-6", className)}>
      <h2 className="font-semibold text-foreground text-lg">Spend limits</h2>
      {isLoading ? (
        <p className="text-muted-foreground text-sm">Loading limits…</p>
      ) : isError ? (
        <p className="text-destructive-foreground text-sm" role="alert">
          Failed to load limits: {errorText(error)}
        </p>
      ) : data ? (
        <>
          <Section title="Default">
            <p className="text-sm">
              {data.default === null
                ? "No default is set."
                : `Everyone without a more specific limit: ${amountText(data.default.limit)}`}
              {data.default !== null ? (
                <RemoveButton target={{ kind: "default" }} what="the default" />
              ) : null}
            </p>
            <SetForm label="Default limit" fields={[]} buildTarget={() => ({ kind: "default" })} />
          </Section>

          <Section title="Groups">
            {groups.length === 0 ? (
              <p className="text-muted-foreground text-sm">No group limits.</p>
            ) : (
              <Table aria-label="Group limits">
                <TableHeader>
                  <TableRow>
                    <TableHead>Group</TableHead>
                    <TableHead>Limit</TableHead>
                    <TableHead className="text-right">Action</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {groups.map((g) => (
                    <TableRow key={g.group}>
                      <TableCell className="font-mono text-xs">{g.group}</TableCell>
                      <TableCell>{amountText(g.limit)}</TableCell>
                      <TableCell className="text-right">
                        <RemoveButton target={{ kind: "group", group: g.group }} what={g.group} />
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
            <SetForm
              label="Group limit"
              fields={[{ name: "group", label: "Group" }]}
              buildTarget={(v) => ({ kind: "group", group: (v.group ?? "").trim() })}
            />
          </Section>

          <Section title="People">
            {people.length === 0 ? (
              <p className="text-muted-foreground text-sm">No personal limits.</p>
            ) : (
              <Table aria-label="Personal limits">
                <TableHeader>
                  <TableRow>
                    <TableHead>Person</TableHead>
                    <TableHead>Subject</TableHead>
                    <TableHead>Limit</TableHead>
                    <TableHead className="text-right">Action</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {people.map((p) => (
                    <TableRow key={p.subject}>
                      <TableCell>{p.username || "—"}</TableCell>
                      <TableCell className="font-mono text-xs">{p.subject}</TableCell>
                      <TableCell>{amountText(p.limit)}</TableCell>
                      <TableCell className="text-right">
                        <RemoveButton
                          target={{ kind: "person", subject: p.subject }}
                          what={p.username || p.subject}
                        />
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
            <SetForm
              label="Personal limit"
              fields={[
                { name: "subject", label: "Subject (user id)" },
                { name: "name", label: "Name (optional)" },
              ]}
              buildTarget={(v) => ({
                kind: "person",
                subject: (v.subject ?? "").trim(),
                name: (v.name ?? "").trim(),
              })}
            />
          </Section>
        </>
      ) : null}
    </section>
  );
}
