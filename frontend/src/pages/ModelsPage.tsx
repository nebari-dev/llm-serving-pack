import { Link } from "react-router-dom";

import { ModelStatusBadge } from "@/components/ModelStatusBadge";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useApiKeys } from "@/hooks/useApiKeys";
import { useModels } from "@/hooks/useModels";
import { modelStatus } from "@/lib/modelStatus";
import { modelPath } from "@/lib/paths";
import type { ApiKey, Model } from "@/lib/types";

/** The home page: the models this person may call, each linking to how to call it. */
export function ModelsPage() {
  const models = useModels();
  const keys = useApiKeys();

  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl tracking-tight">Models</h1>
        <p className="text-muted-foreground text-sm">
          The models you can call. Open one to get its endpoint, an example request and a key.
        </p>
      </header>

      {models.isLoading ? (
        <div role="status" aria-label="Loading models" className="flex flex-col gap-2">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-10 w-full" />
          ))}
        </div>
      ) : models.isError ? (
        <p className="py-6 text-destructive-foreground text-sm">
          Failed to load models:{" "}
          {models.error instanceof Error ? models.error.message : "unknown error"}
        </p>
      ) : !models.data || models.data.length === 0 ? (
        <div className="flex flex-col gap-1 rounded-md border border-border border-dashed p-8 text-center">
          <p className="font-medium text-sm">No models are available to you yet.</p>
          <p className="text-muted-foreground text-sm">
            A model shows up here once your platform admin deploys it and gives you access. Ask them
            which group you need.
          </p>
        </div>
      ) : (
        <Table aria-label="Models">
          <TableHeader>
            <TableRow>
              <TableHead>Model</TableHead>
              <TableHead>Model ID</TableHead>
              <TableHead>Served by</TableHead>
              <TableHead>Status</TableHead>
              <TableHead className="text-right">Your keys</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {models.data.map((model) => (
              <ModelRow
                key={`${model.namespace}/${model.name}`}
                model={model}
                keyCount={keys.data ? countKeys(keys.data, model) : null}
              />
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

function countKeys(keys: ApiKey[], model: Model): number {
  return keys.filter((k) => k.namespace === model.namespace && k.modelName === model.name).length;
}

function ModelRow({ model, keyCount }: { model: Model; keyCount: number | null }) {
  const status = modelStatus(model);
  const ids = model.modelIds;

  return (
    <TableRow>
      <TableCell className="font-medium">
        <Link to={modelPath(model)} className="text-primary underline-offset-2 hover:underline">
          {model.name}
        </Link>
      </TableCell>
      <TableCell className="font-mono text-xs">
        {ids.length === 0 ? (
          <span className="font-sans text-muted-foreground text-sm">Any the provider serves</span>
        ) : (
          ids.join(", ")
        )}
      </TableCell>
      <TableCell className="text-muted-foreground">
        {model.passthrough ? model.provider : "This cluster"}
      </TableCell>
      <TableCell>
        <div className="flex items-center gap-2">
          <ModelStatusBadge model={model} status={status} />
          {status.detail ? (
            <span className="text-muted-foreground text-xs">{status.detail}</span>
          ) : null}
        </div>
      </TableCell>
      <TableCell className="text-right">
        {keyCount === null ? "…" : keyCount === 0 ? "None yet" : keyCount}
      </TableCell>
    </TableRow>
  );
}
