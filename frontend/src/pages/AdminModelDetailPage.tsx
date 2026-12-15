import { ArrowLeft } from "lucide-react";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";

import { ConditionStatusBadge } from "@/components/ConditionStatusBadge";
import { ModelStatusBadge } from "@/components/ModelStatusBadge";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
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
import { formatDate } from "@/lib/format";
import { behindSpec, formatChange, isSwitchedOff } from "@/lib/modelHealth";
import { modelStatus } from "@/lib/modelStatus";
import type { ModelHealth } from "@/lib/types";

/** Admin drill-down for one model: what the operator reports, every condition included. */
export function AdminModelDetailPage() {
  const { kind = "", namespace = "", name = "" } = useParams();
  const { data: models, isLoading, isError, error } = useAdminModels();
  const model = models?.find(
    (m) => m.kind.toLowerCase() === kind && m.namespace === namespace && m.name === name,
  );

  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <Link
        to="/admin/models"
        className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
      >
        <ArrowLeft className="size-4" aria-hidden="true" /> Model health
      </Link>

      {isLoading ? (
        <div className="flex flex-col gap-4" role="status" aria-label="Loading model">
          <Skeleton className="h-8 w-64" />
          <Skeleton className="h-40 w-full" />
        </div>
      ) : isError ? (
        <p className="text-destructive-foreground text-sm">
          Failed to load model health: {error instanceof Error ? error.message : "unknown error"}
        </p>
      ) : !model ? (
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl tracking-tight">Model not found</h1>
          <p className="text-muted-foreground text-sm">
            {namespace}/{name} is not on the cluster. It may have been deleted.
          </p>
        </div>
      ) : (
        <ModelHealthDetail model={model} />
      )}
    </div>
  );
}

function ModelHealthDetail({ model }: { model: ModelHealth }) {
  const status = modelStatus(model);

  return (
    <>
      <header className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="font-semibold text-2xl tracking-tight">{model.name}</h1>
          <ModelStatusBadge model={model} status={status} />
          {status.detail ? (
            <span className="text-muted-foreground text-sm">{status.detail}</span>
          ) : null}
        </div>
        <p className="text-muted-foreground text-sm">
          {model.kind} in <span className="font-mono">{model.namespace}</span>
        </p>
      </header>

      <HealthAlerts model={model} />

      <section aria-labelledby="facts-heading" className="flex flex-col gap-2">
        <h2 id="facts-heading" className="font-semibold text-lg">
          Details
        </h2>
        <dl className="grid grid-cols-[max-content_1fr] gap-x-6 gap-y-2 text-sm">
          <Fact term="Served by">
            {model.passthrough ? model.provider || "Provider not resolved yet" : "This cluster"}
          </Fact>
          <Fact term={model.modelIds.length === 1 ? "Model ID" : "Model IDs"}>
            {model.modelIds.length === 0 ? (
              "Any the provider serves"
            ) : (
              <span className="font-mono text-xs">{model.modelIds.join(", ")}</span>
            )}
          </Fact>
          <Fact term="Access">
            {model.public
              ? "Everyone who is signed in"
              : model.groups.length > 0
                ? `Groups: ${model.groups.join(", ")}`
                : "Nobody: it is not public and names no groups"}
          </Fact>
          {model.passthrough ? null : (
            <>
              <Fact term="Replicas">
                {model.readyReplicas} ready of {model.desiredReplicas}
              </Fact>
              <Fact term="Model size">
                {model.modelSize || "Not known until the download ends"}
              </Fact>
            </>
          )}
          <Fact term="Created">{model.createdAt ? formatDate(model.createdAt) : "—"}</Fact>
          <Fact term="Spec generation">
            {model.generation} (operator has seen {model.observedGeneration || "none yet"})
          </Fact>
        </dl>
      </section>

      <section aria-labelledby="conditions-heading" className="flex flex-col gap-2">
        <h2 id="conditions-heading" className="font-semibold text-lg">
          Conditions
        </h2>
        {model.conditions.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            The operator has reported no conditions for this model yet.
          </p>
        ) : (
          <Table aria-label="Conditions">
            <TableHeader>
              <TableRow>
                <TableHead>Condition</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Reason</TableHead>
                <TableHead>Changed</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {model.conditions.map((c) => (
                <TableRow key={c.type}>
                  <TableCell className="whitespace-normal">
                    <div className="flex flex-col gap-1">
                      <span className="font-medium">{c.type}</span>
                      {c.message ? (
                        <span className="break-words text-muted-foreground text-xs">
                          {c.message}
                        </span>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell>
                    <ConditionStatusBadge status={c.status} off={isSwitchedOff(c)} />
                  </TableCell>
                  <TableCell className="whitespace-nowrap">{c.reason || "—"}</TableCell>
                  <TableCell className="whitespace-nowrap text-muted-foreground">
                    {formatChange(c.lastTransitionTime)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </section>
    </>
  );
}

function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-muted-foreground">{term}</dt>
      <dd>{children}</dd>
    </>
  );
}

/** What an admin should know first: the operator lagging the spec, or a download in progress. */
function HealthAlerts({ model }: { model: ModelHealth }) {
  return (
    <>
      {behindSpec(model) ? (
        <Alert variant="warning">
          <AlertTitle>The operator has not caught up with the latest change</AlertTitle>
          <AlertDescription>
            The spec is at generation {model.generation}, and this status is from generation{" "}
            {model.observedGeneration}. Check the operator's logs if this lasts.
          </AlertDescription>
        </Alert>
      ) : null}
      {model.phase === "Downloading" ? (
        <Alert>
          <AlertTitle>Downloading the model weights</AlertTitle>
          <AlertDescription>
            The operator does not report download progress. To follow it, read the logs of the model
            pod's download init container.
          </AlertDescription>
        </Alert>
      ) : null}
    </>
  );
}
