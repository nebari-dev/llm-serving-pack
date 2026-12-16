import { useAtom } from "jotai";
import { type FormEvent, useEffect, useState } from "react";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { useCreateKey } from "@/hooks/useApiKeys";
import { useModels } from "@/hooks/useModels";
import { dialogAtom } from "@/store/dialogAtoms";

/** The lifetimes offered for a new key, in days; "never" keeps it until revoked. */
const lifetimes = [
  { value: "never", label: "Never" },
  { value: "30", label: "In 30 days" },
  { value: "90", label: "In 90 days" },
  { value: "365", label: "In 1 year" },
];

export function CreateKeyDialog() {
  const [dialog, setDialog] = useAtom(dialogAtom);
  const { data: models } = useModels();
  const createKey = useCreateKey();

  const [modelName, setModelName] = useState("");
  const [description, setDescription] = useState("");
  const [lifetime, setLifetime] = useState("never");
  const [fieldError, setFieldError] = useState<string | null>(null);

  const open = dialog.type === "create";
  const preset = dialog.type === "create" ? dialog.model?.name : undefined;

  // Opened from a model's page: that model is already chosen.
  useEffect(() => {
    if (open && preset) {
      setModelName(preset);
    }
  }, [open, preset]);

  // Base UI's Select renders the raw value unless given a label mapping, so we
  // derive {label, value} items once and reuse them for both the options and
  // the trigger's value→label lookup.
  const modelItems = (models ?? []).map((model) => ({
    value: model.name,
    label: model.namespace ? `${model.namespace}/${model.name}` : model.name,
  }));

  function close() {
    setDialog({ type: "none" });
    setModelName("");
    setDescription("");
    setLifetime("never");
    setFieldError(null);
  }

  async function onSubmit(event: FormEvent) {
    event.preventDefault();
    setFieldError(null);

    if (!modelName) {
      setFieldError("Please select a model.");
      return;
    }

    try {
      const expiresAt =
        lifetime === "never"
          ? undefined
          : new Date(Date.now() + Number(lifetime) * 86_400_000).toISOString();
      const result = await createKey.mutateAsync({
        modelName,
        description: description.trim(),
        expiresAt,
      });
      const model = models?.find((m) => m.name === modelName);
      setDialog({
        type: "created",
        clientId: result.clientId,
        apiKey: result.apiKey,
        model: model ? { namespace: model.namespace, name: model.name } : undefined,
      });
      setModelName("");
      setDescription("");
      setLifetime("never");
    } catch (err) {
      setFieldError(
        `Failed to create key: ${err instanceof Error ? err.message : "unknown error"}`,
      );
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !next && close()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Create API Key</DialogTitle>
        </DialogHeader>
        <form onSubmit={onSubmit} className="flex flex-col gap-4">
          <div className="flex flex-col gap-2">
            <Label htmlFor="model-select">Model</Label>
            <Select
              items={modelItems}
              value={modelName}
              onValueChange={(value) => setModelName((value as string | null) ?? "")}
            >
              <SelectTrigger id="model-select" className="w-full">
                <SelectValue>
                  {(value) =>
                    modelItems.find((item) => item.value === value)?.label ?? "Select a model"
                  }
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                {modelItems.map((item) => (
                  <SelectItem key={item.value} value={item.value}>
                    {item.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <div className="flex flex-col gap-2">
            <Label htmlFor="description-input">Description</Label>
            <Input
              id="description-input"
              value={description}
              maxLength={200}
              placeholder="e.g. Research notebook"
              onChange={(e) => setDescription(e.target.value)}
            />
          </div>

          <div className="flex flex-col gap-2">
            <Label htmlFor="expiry-select">Expires</Label>
            <Select
              items={lifetimes}
              value={lifetime}
              onValueChange={(value) => setLifetime((value as string | null) ?? "never")}
            >
              <SelectTrigger id="expiry-select" className="w-full">
                <SelectValue>
                  {(value) => lifetimes.find((l) => l.value === value)?.label ?? "Never"}
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                {lifetimes.map((l) => (
                  <SelectItem key={l.value} value={l.value}>
                    {l.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <p className="text-muted-foreground text-xs">
              An expired key stops working within a minute of its expiry.
            </p>
          </div>

          {fieldError ? <p className="text-destructive-foreground text-sm">{fieldError}</p> : null}

          <DialogFooter>
            <Button type="button" variant="secondary" onClick={close}>
              Cancel
            </Button>
            {/* Nebari's Button defaults its rendered element to type="button", so a
                bare type="submit" prop is overridden — pass it via the render element. */}
            <Button render={<button type="submit" />} disabled={createKey.isPending}>
              {createKey.isPending ? "Creating…" : "Create"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
