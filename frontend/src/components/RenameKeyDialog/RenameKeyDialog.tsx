import { useAtom } from "jotai";
import { type FormEvent, useEffect, useState } from "react";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useRenameKey } from "@/hooks/useApiKeys";
import { dialogAtom } from "@/store/dialogAtoms";

/** Changes a key's name (its description). The key itself keeps working. */
export function RenameKeyDialog() {
  const [dialog, setDialog] = useAtom(dialogAtom);
  const renameKey = useRenameKey();
  const key = dialog.type === "rename" ? dialog.key : null;
  const [name, setName] = useState("");
  const [error, setError] = useState("");

  useEffect(() => {
    if (key) {
      setName(key.description);
      setError("");
    }
  }, [key]);

  function close() {
    setDialog({ type: "none" });
  }

  async function onSubmit(event: FormEvent) {
    event.preventDefault();
    if (!key) {
      return;
    }
    try {
      await renameKey.mutateAsync({ key, description: name.trim() });
      close();
    } catch (err) {
      setError(err instanceof Error ? err.message : "unknown error");
    }
  }

  return (
    <Dialog open={key !== null} onOpenChange={(next) => !next && close()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Rename API key</DialogTitle>
          <DialogDescription>
            Only the name changes. The key keeps working, and apps using it need no change.
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={onSubmit} className="flex flex-col gap-4">
          <div className="flex flex-col gap-2">
            <Label htmlFor="rename-input">Name / Description</Label>
            <Input
              id="rename-input"
              value={name}
              maxLength={200}
              onChange={(e) => setName(e.target.value)}
              autoFocus
            />
            <p className="font-mono text-muted-foreground text-xs">{key?.clientId}</p>
          </div>
          {error && (
            <p role="alert" className="text-destructive-foreground text-sm">
              Failed to rename the key: {error}
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="secondary" onClick={close}>
              Cancel
            </Button>
            {/* The Button renders type="button"; submit goes through the render element. */}
            <Button
              render={<button type="submit" />}
              disabled={renameKey.isPending || name.trim() === key?.description}
            >
              {renameKey.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
