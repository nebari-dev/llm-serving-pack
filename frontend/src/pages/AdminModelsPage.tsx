import { Link } from "react-router-dom";

import { ConditionStatusBadge } from "@/components/ConditionStatusBadge";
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
import { useAdminModels } from "@/hooks/useAdminModels";
import { formatChange, headlineCondition, isSwitchedOff, needsAttention } from "@/lib/modelHealth";
import { modelStatus } from "@/lib/modelStatus";
import { adminModelPath } from "@/lib/paths";
import type { ModelHealth } from "@/lib/types";

/** Admin > Model health: every model on the cluster and what the operator last reported for it. */
export function AdminModelsPage() {
  const { data: models, isLoading, isError, error } = useAdminModels();
  const attention = models?.filter(needsAttention).length ?? 0;

  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl tracking-tight">Model health</h1>
        <p className="text-muted-foreground text-sm">
          Every model on the cluster, whoever may use it, as the operator last reported it. Open one
          to see its conditions.
        </p>
      </header>

      {isLoading ? (
        <div role="status" aria-label="Loading models" className="flex flex-col gap-2">
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-10 w-full" />
          ))}
        </div>
      ) : isError ? (
        <p className="py-6 text-destructive-foreground text-sm">
          Failed to load model health: {error instanceof Error ? error.message : "unknown error"}
        </p>
      ) : !models || models.length === 0 ? (
        <div className="flex flex-col gap-1 rounded-md border border-border border-dashed p-8 text-center">
          <p className="font-medium text-sm">No models are deployed.</p>
          <p className="text-muted-foreground text-sm">
            Models appear here once an LLMModel or PassthroughModel exists on the cluster.
          </p>
        </div>
      ) : (
        <>
          <p className="text-sm" aria-live="polite">
            {attention === 0
              ? `All ${models.length} models are ready.`
              : `${attention} of ${models.length} models need attention.`}
          </p>
          <Table aria-label="Model health">
            <TableHeader>
              <TableRow>
                <TableHead>Model</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Latest condition</TableHead>
                <TableHead>Served by</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {models.map((model) => (
                <HealthRow key={`${model.kind}/${model.namespace}/${model.name}`} model={model} />
              ))}
            </TableBody>
          </Table>
        </>
      )}
    </div>
  );
}

function HealthRow({ model }: { model: ModelHealth }) {
  const status = modelStatus(model);
  const cond = headlineCondition(model);

  return (
    <TableRow>
      <TableCell>
        <div className="flex flex-col">
          <Link
            to={adminModelPath(model)}
            className="whitespace-nowrap font-medium text-primary underline-offset-2 hover:underline"
          >
            {model.name}
          </Link>
          <span className="whitespace-nowrap font-mono text-muted-foreground text-xs">
            {model.namespace}
          </span>
        </div>
      </TableCell>
      <TableCell>
        <div className="flex flex-col items-start gap-1">
          <ModelStatusBadge model={model} status={status} />
          {status.detail ? (
            <span className="whitespace-nowrap text-muted-foreground text-xs">{status.detail}</span>
          ) : null}
        </div>
      </TableCell>
      <TableCell>
        {cond ? (
          <div className="flex items-center gap-2">
            <ConditionStatusBadge status={cond.status} off={isSwitchedOff(cond)} />
            <div className="flex flex-col">
              <span className="text-sm">{cond.type}</span>
              <span className="whitespace-nowrap text-muted-foreground text-xs">
                {[cond.reason, formatChange(cond.lastTransitionTime)]
                  .filter((part) => part && part !== "—")
                  .join(" · ")}
              </span>
            </div>
          </div>
        ) : (
          <span className="text-muted-foreground text-sm">None reported</span>
        )}
      </TableCell>
      <TableCell className="whitespace-nowrap text-muted-foreground">
        {model.passthrough ? model.provider || "Provider" : "This cluster"}
      </TableCell>
    </TableRow>
  );
}
