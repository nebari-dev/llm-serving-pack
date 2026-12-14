import type { ModelCondition, ModelHealth } from "@/lib/types";

/**
 * Whether a model needs an admin's look: its phase is anything but Ready, or
 * a condition is False. An Unknown condition is a step still in progress, not
 * a fault, so it does not count on its own.
 */
export function needsAttention(model: ModelHealth): boolean {
  return model.phase !== "Ready" || model.conditions.some((c) => c.status === "False");
}

/** The condition to show in a one-line summary: the newest False one, else the newest. */
export function headlineCondition(model: ModelHealth): ModelCondition | undefined {
  return model.conditions.find((c) => c.status === "False") ?? model.conditions[0];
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
