import { Link } from "react-router-dom";

import { ModelStatusBadge } from "@/components/ModelStatusBadge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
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
        <ul aria-label="Loading models" className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
          {[0, 1, 2].map((i) => (
            <li key={i}>
              <Skeleton className="h-36 w-full" />
            </li>
          ))}
        </ul>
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
        <ul aria-label="Models" className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
          {models.data.map((model) => (
            <li key={`${model.namespace}/${model.name}`}>
              <ModelCard model={model} keyCount={keys.data ? countKeys(keys.data, model) : null} />
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function countKeys(keys: ApiKey[], model: Model): number {
  return keys.filter((k) => k.namespace === model.namespace && k.modelName === model.name).length;
}

function ModelCard({ model, keyCount }: { model: Model; keyCount: number | null }) {
  const status = modelStatus(model);
  const ids = model.modelIds;

  // The title's link covers the whole card; the card shows its focus ring.
  return (
    <Card className="relative h-full transition-colors hover:border-border-strong has-[a:focus-visible]:ring-2 has-[a:focus-visible]:ring-ring">
      <CardHeader>
        <CardTitle>
          <Link
            to={modelPath(model)}
            className="underline-offset-2 after:absolute after:inset-0 hover:underline focus-visible:outline-none"
          >
            {model.name}
          </Link>
        </CardTitle>
        <CardDescription>
          {model.passthrough ? `External provider: ${model.provider}` : "Served on this cluster"}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <dl className="flex flex-col gap-1 text-sm">
          <div className="flex gap-2">
            <dt className="text-muted-foreground">{ids.length > 1 ? "Model IDs" : "Model ID"}</dt>
            <dd className="min-w-0 truncate font-mono text-xs leading-5">
              {ids.length === 0 ? "Any the provider serves" : ids.join(", ")}
            </dd>
          </div>
          <div className="flex gap-2">
            <dt className="text-muted-foreground">Your keys</dt>
            <dd>{keyCount === null ? "…" : keyCount === 0 ? "None yet" : keyCount}</dd>
          </div>
        </dl>
        <div className="flex items-center gap-2">
          <ModelStatusBadge model={model} status={status} />
          {status.detail ? (
            <span className="text-muted-foreground text-xs">{status.detail}</span>
          ) : null}
        </div>
      </CardContent>
    </Card>
  );
}
