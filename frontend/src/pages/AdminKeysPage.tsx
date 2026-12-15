import { Trash2 } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useAdminKeys, useAdminRevokeKey } from "@/hooks/useAdminKeys";
import { formatDate, formatExpiry, formatLastUsed } from "@/lib/format";
import { modelPath } from "@/lib/paths";
import type { AdminKey, LastUsed, OwnerSeen } from "@/lib/types";

/** An owner and their keys, newest first, as the server sorts them. */
interface Owner {
  name: string;
  seenAt: string | null;
  keys: AdminKey[];
}

function byOwner(keys: AdminKey[]): Owner[] {
  const owners = new Map<string, Owner>();
  for (const k of keys) {
    const o = owners.get(k.creator) ?? { name: k.creator, seenAt: k.ownerSeenAt, keys: [] };
    o.keys.push(k);
    owners.set(k.creator, o);
  }
  return [...owners.values()];
}

/** An owner is away when the records say they haven't signed in within their window. */
const away = (o: Owner, seen: OwnerSeen) => seen?.available === true && o.seenAt === null;

/**
 * Admin > API keys: every live key on the cluster, grouped by owner, with
 * when each owner last signed in, so keys of people who left stand out.
 */
export function AdminKeysPage() {
  const { data, isLoading, isError, error } = useAdminKeys();
  const [onlyAway, setOnlyAway] = useState(false);
  const [revoking, setRevoking] = useState<AdminKey | null>(null);

  const owners = data ? byOwner(data.keys) : [];
  const awayOwners = owners.filter((o) => away(o, data?.ownerSeen ?? null));
  // With no away owner left, such as after their last key is revoked, the
  // filter has nothing to show and its button is gone: show everyone.
  const shown = onlyAway && awayOwners.length > 0 ? awayOwners : owners;

  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl tracking-tight">API keys</h1>
        <p className="text-muted-foreground text-sm">
          Every live key on the cluster, by owner, with when each owner last signed in. A key keeps
          working after its owner leaves, until someone revokes it.
        </p>
      </header>

      {isLoading ? (
        <div role="status" aria-label="Loading keys" className="flex flex-col gap-2">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-10 w-full" />
          ))}
        </div>
      ) : isError || !data ? (
        <p className="py-6 text-destructive-foreground text-sm">
          Failed to load keys: {error instanceof Error ? error.message : "unknown error"}
        </p>
      ) : owners.length === 0 ? (
        <p className="py-6 text-muted-foreground text-sm">Nobody has an API key yet.</p>
      ) : (
        <>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-sm" aria-live="polite">
              {data.keys.length} keys across {owners.length} people.{" "}
              <SeenSummary seen={data.ownerSeen} away={awayOwners.length} />
            </p>
            {data.ownerSeen?.available && awayOwners.length > 0 && (
              <Button
                variant="outline"
                size="sm"
                aria-pressed={onlyAway}
                onClick={() => setOnlyAway((v) => !v)}
              >
                {onlyAway
                  ? "Show everyone"
                  : `Show only owners not seen in ${data.ownerSeen.maxAgeDays} days`}
              </Button>
            )}
          </div>
          {shown.map((o) => (
            <OwnerKeys
              key={o.name}
              owner={o}
              seen={data.ownerSeen}
              lastUsed={data.lastUsed}
              onRevoke={setRevoking}
            />
          ))}
        </>
      )}

      <RevokeDialog keyToRevoke={revoking} onClose={() => setRevoking(null)} />
    </div>
  );
}

function SeenSummary({ seen, away }: { seen: OwnerSeen; away: number }) {
  if (!seen) {
    return (
      <span className="text-muted-foreground">
        Sign-ins aren't recorded on this install, so owners' last sign-in is unknown.
      </span>
    );
  }
  if (!seen.available) {
    return (
      <span className="text-muted-foreground">Owners' last sign-in can't be read right now.</span>
    );
  }
  if (away === 0) {
    return (
      <span className="text-muted-foreground">
        Every owner signed in within {seen.maxAgeDays} days.
      </span>
    );
  }
  return (
    <span>
      {away} {away === 1 ? "owner hasn't" : "owners haven't"} signed in for {seen.maxAgeDays} days
      or more.
    </span>
  );
}

function OwnerKeys({
  owner,
  seen,
  lastUsed,
  onRevoke,
}: {
  owner: Owner;
  seen: OwnerSeen;
  lastUsed: LastUsed;
  onRevoke: (k: AdminKey) => void;
}) {
  return (
    <section aria-labelledby={`owner-${owner.name}`} className="flex flex-col gap-2">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h2 id={`owner-${owner.name}`} className="font-semibold text-base">
          {owner.name}
        </h2>
        {seen?.available &&
          (owner.seenAt ? (
            <span className="text-muted-foreground text-sm">
              Last signed in {formatDate(owner.seenAt)}
            </span>
          ) : (
            <Badge variant="outline">Not seen in {seen.maxAgeDays} days</Badge>
          ))}
        <span className="text-muted-foreground text-sm">
          {owner.keys.length} {owner.keys.length === 1 ? "key" : "keys"}
        </span>
      </div>
      <Table aria-label={`${owner.name}'s keys`} className="table-fixed">
        <TableHeader>
          <TableRow>
            <TableHead className="w-[34%]">Name / Client ID</TableHead>
            <TableHead className="w-[18%]">Model</TableHead>
            <TableHead className="w-[15%]">Created</TableHead>
            {lastUsed ? <TableHead className="w-[18%]">Last used</TableHead> : null}
            <TableHead className="w-[15%] text-right">Action</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {owner.keys.map((k) => (
            <TableRow key={`${k.namespace}/${k.modelName}/${k.clientId}`}>
              <TableCell>
                <div>{k.description || "No name"}</div>
                <div className="break-all font-mono text-muted-foreground text-xs">
                  {k.clientId}
                </div>
              </TableCell>
              <TableCell>
                <Link
                  to={modelPath({ namespace: k.namespace, name: k.modelName })}
                  className="text-primary underline-offset-2 hover:underline"
                >
                  {k.modelName}
                </Link>
              </TableCell>
              <TableCell className="text-muted-foreground">
                <div>{formatDate(k.createdAt)}</div>
                {k.expiresAt ? (
                  <div className="text-xs">
                    {formatExpiry(k.expiresAt) === "Expired"
                      ? "Expired"
                      : `Expires ${formatDate(k.expiresAt)}`}
                  </div>
                ) : null}
              </TableCell>
              {lastUsed ? (
                <TableCell className="text-muted-foreground">
                  {formatLastUsed(k, lastUsed)}
                </TableCell>
              ) : null}
              <TableCell className="text-right">
                <Button
                  variant="ghost"
                  size="sm"
                  aria-label={`Revoke ${k.description || k.clientId}`}
                  onClick={() => onRevoke(k)}
                >
                  <Trash2 className="size-4" /> Revoke
                </Button>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </section>
  );
}

function RevokeDialog({
  keyToRevoke,
  onClose,
}: {
  keyToRevoke: AdminKey | null;
  onClose: () => void;
}) {
  const revoke = useAdminRevokeKey();
  const [error, setError] = useState("");
  const label = keyToRevoke?.description || keyToRevoke?.clientId || "";

  async function confirm() {
    if (!keyToRevoke) {
      return;
    }
    try {
      await revoke.mutateAsync(keyToRevoke);
      setError("");
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : "unknown error");
    }
  }

  return (
    <Dialog
      open={keyToRevoke !== null}
      onOpenChange={(next) => {
        if (!next) {
          setError("");
          onClose();
        }
      }}
    >
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Revoke {keyToRevoke?.creator}'s key?</DialogTitle>
          <DialogDescription>
            This permanently disables "{label}" on {keyToRevoke?.modelName}. Any application using
            it loses access at once. This can't be undone.
          </DialogDescription>
        </DialogHeader>
        {error && (
          <p role="alert" className="text-destructive-foreground text-sm">
            Failed to revoke the key: {error}
          </p>
        )}
        <DialogFooter>
          <Button type="button" variant="secondary" onClick={onClose}>
            Cancel
          </Button>
          <Button type="button" variant="destructive" onClick={confirm} disabled={revoke.isPending}>
            <Trash2 className="size-4" /> {revoke.isPending ? "Revoking…" : "Revoke key"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
