import { Badge } from "@/components/ui/badge";
import { type ModelStatus, modelStatus, type StatusTone } from "@/lib/modelStatus";
import type { Model } from "@/lib/types";
import { cn } from "@/lib/utils";

// Theme status tokens, so branding and dark mode carry through.
const toneClass: Record<StatusTone, string> = {
  ready: "bg-success text-success-foreground",
  pending: "bg-warning text-warning-foreground",
  error: "bg-destructive text-destructive-foreground",
  unknown: "bg-secondary text-secondary-foreground",
};

/** The operator's phase for a model, as a colored chip. */
export function ModelStatusBadge({
  model,
  status = modelStatus(model),
  className,
}: {
  model: Model;
  status?: ModelStatus;
  className?: string;
}) {
  return <Badge className={cn(toneClass[status.tone], className)}>{status.label}</Badge>;
}
