import { useSetAtom } from "jotai";
import { Plus } from "lucide-react";
import { Link } from "react-router-dom";

import { KeyRowActions } from "@/components/KeyRowActions";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useAccess } from "@/hooks/useAccess";
import { useApiKeys, useKeysLastUsed } from "@/hooks/useApiKeys";
import { useMyUsage } from "@/hooks/useMyUsage";
import { formatDate, formatExpiry, formatLastUsed, formatSpend } from "@/lib/format";
import { modelPath } from "@/lib/paths";
import type { ModelRef } from "@/lib/types";
import { cn } from "@/lib/utils";
import { dialogAtom } from "@/store/dialogAtoms";

/**
 * The person's API keys, with a button to create one. Given a `model`, it
 * lists only that model's keys and creates keys for it.
 */
export function KeysCard({
  className,
  model,
  title = "My API Keys",
}: {
  className?: string;
  model?: ModelRef;
  title?: string;
}) {
  const setDialog = useSetAtom(dialogAtom);
  const { data: allKeys, isLoading, isError, error } = useApiKeys();
  // Spend per key, where the install offers My usage. A failed read hides
  // the numbers, never the keys.
  const { myUsage } = useAccess();
  const usage = useMyUsage();
  const spentBy = new Map(usage.data?.byKey.map((r) => [r.clientId, r.spent]));
  const spendCell = (clientId: string) =>
    usage.isSuccess ? formatSpend(spentBy.get(clientId) ?? "0") : usage.isError ? "—" : "…";

  // Last use, where usage tracking is on: null hides the column.
  const { data: lastUsed } = useKeysLastUsed();

  const keys = model
    ? allKeys?.filter((k) => k.namespace === model.namespace && k.modelName === model.name)
    : allKeys;
  // The Expires column shows once any key can expire.
  const expiring = keys?.some((k) => k.expiresAt) ?? false;

  return (
    <section className={cn("flex flex-col gap-4", className)}>
      <div className="flex items-center justify-between gap-4">
        <h2 className="font-semibold text-foreground text-lg">{title}</h2>
        <Button onClick={() => setDialog({ type: "create", model })}>
          <Plus className="size-4" /> Create new key
        </Button>
      </div>

      {isLoading ? (
        <p className="py-6 text-muted-foreground text-sm">Loading keys…</p>
      ) : isError ? (
        <p className="py-6 text-destructive-foreground text-sm">
          Failed to load keys: {error instanceof Error ? error.message : "unknown error"}
        </p>
      ) : !keys || keys.length === 0 ? (
        <p className="py-6 text-muted-foreground text-sm">
          {model
            ? "You have no keys for this model yet. Create one to call it."
            : "No API keys yet. Create one to call a model."}
        </p>
      ) : (
        <Table aria-label={title}>
          <TableHeader>
            <TableRow>
              <TableHead>Name / Description</TableHead>
              <TableHead>Client ID</TableHead>
              {model ? null : <TableHead>Model</TableHead>}
              <TableHead>Created</TableHead>
              {lastUsed ? <TableHead>Last used</TableHead> : null}
              {expiring ? <TableHead>Expires</TableHead> : null}
              {myUsage ? <TableHead className="text-right">This month</TableHead> : null}
              <TableHead className="text-right">Action</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {keys.map((key) => (
              <TableRow key={`${key.namespace}/${key.modelName}/${key.clientId}`}>
                <TableCell>{key.description || "—"}</TableCell>
                <TableCell className="font-mono text-xs">{key.clientId}</TableCell>
                {model ? null : (
                  <TableCell>
                    <Link
                      to={modelPath({ namespace: key.namespace, name: key.modelName })}
                      className="text-primary underline-offset-2 hover:underline"
                    >
                      {key.modelName}
                    </Link>
                  </TableCell>
                )}
                <TableCell className="text-muted-foreground">{formatDate(key.createdAt)}</TableCell>
                {lastUsed ? (
                  <TableCell
                    className="text-muted-foreground"
                    title={lastUsed.available ? undefined : "Usage can't be read right now."}
                  >
                    {formatLastUsed(key, lastUsed)}
                  </TableCell>
                ) : null}
                {expiring ? (
                  <TableCell className="whitespace-nowrap text-muted-foreground">
                    {formatExpiry(key.expiresAt)}
                  </TableCell>
                ) : null}
                {myUsage ? (
                  <TableCell className="text-right tabular-nums">
                    {spendCell(key.clientId)}
                  </TableCell>
                ) : null}
                <TableCell className="text-right">
                  <KeyRowActions apiKey={key} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </section>
  );
}
