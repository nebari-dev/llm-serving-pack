import type { Model } from "@/lib/types";

export type StatusTone = "ready" | "pending" | "error" | "unknown";

export interface ModelStatus {
  /** One or two words for a badge, such as "Ready" or "Starting". */
  label: string;
  /** Replica progress for a model the pack serves, such as "1 of 2 replicas ready". */
  detail: string;
  tone: StatusTone;
  /** True when requests can reach the model, fully or in part. */
  callable: boolean;
}

/**
 * What to tell a person about a model's readiness. It repeats the operator's
 * phase and never judges readiness itself: no phase reads as "No status".
 */
export function modelStatus(model: Model): ModelStatus {
  const detail =
    model.passthrough || model.desiredReplicas === 0
      ? ""
      : `${model.readyReplicas} of ${model.desiredReplicas} replicas ready`;

  switch (model.phase) {
    case "Ready":
      return { label: "Ready", detail, tone: "ready", callable: true };
    case "Degraded":
      return { label: "Degraded", detail, tone: "pending", callable: true };
    case "Pending":
    case "Downloading":
    case "Starting":
      return { label: model.phase, detail, tone: "pending", callable: false };
    case "Error":
      return { label: "Error", detail, tone: "error", callable: false };
    default:
      return { label: "No status", detail, tone: "unknown", callable: false };
  }
}
