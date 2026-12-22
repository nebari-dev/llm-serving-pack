import type { ModelCondition, ModelHealth } from "@/lib/types";

/**
 * The reason the operator gives an endpoint condition when the model's spec
 * switches that endpoint off (operator/internal/controller/conditions.go). The
 * condition is False like a failure, but on purpose.
 */
const ENDPOINT_DISABLED = "EndpointDisabled";

/** True for the condition of an endpoint the spec switched off: False, but not a fault. */
export function isSwitchedOff(c: ModelCondition): boolean {
  return c.status === "False" && c.reason === ENDPOINT_DISABLED;
}

const isFault = (c: ModelCondition) => c.status === "False" && !isSwitchedOff(c);

/**
 * Whether a model needs an admin's look: its phase is anything but Ready, or
 * a condition is False. An Unknown condition is a step still in progress, not
 * a fault, so it does not count on its own. Nor does an endpoint the spec
 * switched off.
 */
export function needsAttention(model: ModelHealth): boolean {
  return model.phase !== "Ready" || model.conditions.some(isFault);
}

/**
 * The condition to show in a one-line summary: the newest fault, else the
 * newest that is not a switched-off endpoint, else the newest.
 */
export function headlineCondition(model: ModelHealth): ModelCondition | undefined {
  return (
    model.conditions.find(isFault) ??
    model.conditions.find((c) => !isSwitchedOff(c)) ??
    model.conditions[0]
  );
}

/** True when the operator has not yet acted on the model's latest spec change. */
export function behindSpec(model: ModelHealth): boolean {
  return model.observedGeneration > 0 && model.observedGeneration < model.generation;
}

/** A condition's last change as a short local date and time, or "—". */
export function formatChange(iso: string | null): string {
  if (!iso) {
    return "—";
  }
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return "—";
  }
  return d.toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "numeric",
    minute: "2-digit",
  });
}
