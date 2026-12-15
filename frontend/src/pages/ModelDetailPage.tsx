import { ArrowLeft } from "lucide-react";
import { Link, useParams } from "react-router-dom";

import { getAppConfig } from "@/app/config";
import { CodeBlock } from "@/components/CodeBlock";
import { CreateKeyDialog } from "@/components/CreateKeyDialog";
import { ErrorBanner } from "@/components/ErrorBanner";
import { KeyCreatedDialog } from "@/components/KeyCreatedDialog";
import { KeysCard } from "@/components/KeysCard";
import { ModelStatusBadge } from "@/components/ModelStatusBadge";
import { RenameKeyDialog } from "@/components/RenameKeyDialog";
import { RevokeKeyDialog } from "@/components/RevokeKeyDialog";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsIndicator, TabsList, TabsPanel, TabsTab } from "@/components/ui/tabs";
import { useModels } from "@/hooks/useModels";
import { type ModelStatus, modelStatus } from "@/lib/modelStatus";
import { API_KEY_ENV, baseUrl, curlSnippet, pythonSnippet } from "@/lib/snippets";
import type { Model } from "@/lib/types";

/** How to call one model: its endpoint, example requests and the person's keys for it. */
export function ModelDetailPage() {
  const { namespace = "", name = "" } = useParams();
  const { data: models, isLoading, isError, error } = useModels();
  const model = models?.find((m) => m.namespace === namespace && m.name === name);

  return (
    <>
      <div className="flex w-full flex-col gap-6 px-10 py-8">
        <Link
          to="/"
          className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
        >
          <ArrowLeft className="size-4" aria-hidden="true" /> All models
        </Link>

        {isLoading ? (
          <div className="flex flex-col gap-4" role="status" aria-label="Loading model">
            <Skeleton className="h-8 w-64" />
            <Skeleton className="h-40 w-full" />
          </div>
        ) : isError ? (
          <p className="text-destructive-foreground text-sm">
            Failed to load models: {error instanceof Error ? error.message : "unknown error"}
          </p>
        ) : !model ? (
          <div className="flex flex-col gap-1">
            <h1 className="font-semibold text-2xl tracking-tight">Model not found</h1>
            <p className="text-muted-foreground text-sm">
              {name} is not available to you. It may have been removed, or you may not have access
              to it. Ask your platform admin.
            </p>
          </div>
        ) : (
          <ModelDetail model={model} />
        )}
      </div>

      <CreateKeyDialog />
      <KeyCreatedDialog />
      <RevokeKeyDialog />
      <RenameKeyDialog />
    </>
  );
}

function ModelDetail({ model }: { model: Model }) {
  const status = modelStatus(model);
  const gatewayUrl = getAppConfig()?.gatewayUrl;
  const ids = model.modelIds;
  const exampleId = ids[0];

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
          {model.passthrough
            ? `Routed to the external provider ${model.provider}.`
            : "Served on this cluster."}{" "}
          {model.public
            ? "Everyone who signs in may use it."
            : `Members of ${model.groups.join(", ") || "its groups"} may use it.`}
        </p>
      </header>

      <ErrorBanner />

      <ReadinessAlert status={status} />

      <section className="flex flex-col gap-3" aria-labelledby="endpoint-heading">
        <h2 id="endpoint-heading" className="font-semibold text-foreground text-lg">
          Endpoint
        </h2>
        <p className="text-muted-foreground text-sm">
          The API is OpenAI-compatible. Point any OpenAI client at this base URL and send your key
          as a bearer token.
        </p>
        <CodeBlock code={baseUrl(gatewayUrl)} label="Base URL" />
        {gatewayUrl ? null : (
          <Alert>
            <AlertDescription>
              This install does not publish its endpoint address. Ask your platform admin for it and
              use it in place of &lt;gateway-url&gt;.
            </AlertDescription>
          </Alert>
        )}

        <h3 className="pt-2 font-medium text-sm">{ids.length > 1 ? "Model IDs" : "Model ID"}</h3>
        {ids.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            Use any model ID {model.provider} serves in the request's <code>model</code> field.
          </p>
        ) : (
          <>
            <ul className="flex flex-wrap gap-2">
              {ids.map((id) => (
                <li key={id}>
                  <code className="rounded-sm bg-muted px-1.5 py-0.5 font-mono text-xs">{id}</code>
                </li>
              ))}
            </ul>
            {ids.length > 1 ? (
              <p className="text-muted-foreground text-sm">
                Put any of these in the request's <code>model</code> field. The examples use the
                first.
              </p>
            ) : null}
          </>
        )}
      </section>

      <section className="flex flex-col gap-3" aria-labelledby="example-heading">
        <h2 id="example-heading" className="font-semibold text-foreground text-lg">
          Example request
        </h2>
        <p className="text-muted-foreground text-sm">
          The examples read your key from <code>{API_KEY_ENV}</code>. Set it first, for example{" "}
          <code>export {API_KEY_ENV}=&lt;your key&gt;</code>.
        </p>
        <Tabs defaultValue="curl">
          <TabsList aria-label="Example language">
            <TabsTab value="curl">curl</TabsTab>
            <TabsTab value="python">Python</TabsTab>
            <TabsIndicator />
          </TabsList>
          <TabsPanel value="curl" className="pt-3">
            <CodeBlock code={curlSnippet(gatewayUrl, exampleId)} label="curl example" />
          </TabsPanel>
          <TabsPanel value="python" className="flex flex-col gap-2 pt-3">
            <p className="text-muted-foreground text-sm">
              Uses the OpenAI Python SDK: <code>pip install openai</code>.
            </p>
            <CodeBlock code={pythonSnippet(gatewayUrl, exampleId)} label="Python example" />
          </TabsPanel>
        </Tabs>
      </section>

      <KeysCard model={{ namespace: model.namespace, name: model.name }} title="Your keys" />
    </>
  );
}

/** Says when requests will fail, and what to do about it. */
function ReadinessAlert({ status }: { status: ModelStatus }) {
  switch (status.tone) {
    case "ready":
      return null;
    case "error":
      return (
        <Alert variant="destructive">
          <AlertTitle>This model reports an error</AlertTitle>
          <AlertDescription>
            Requests to it fail. Ask your platform admin to check it.
          </AlertDescription>
        </Alert>
      );
    case "pending":
      return status.callable ? (
        <Alert variant="warning">
          <AlertTitle>This model is degraded</AlertTitle>
          <AlertDescription>Some of it is down. Requests may be slow or fail.</AlertDescription>
        </Alert>
      ) : (
        <Alert variant="warning">
          <AlertTitle>This model is not ready yet</AlertTitle>
          <AlertDescription>
            It is {status.label.toLowerCase()}. Requests fail until it is ready. You can create a
            key now and use it then.
          </AlertDescription>
        </Alert>
      );
    default:
      return (
        <Alert>
          <AlertTitle>No status yet</AlertTitle>
          <AlertDescription>
            The model has not reported whether it is ready. Requests may fail.
          </AlertDescription>
        </Alert>
      );
  }
}
