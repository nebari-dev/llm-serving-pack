import type { ModelRef } from "@/lib/types";

/** The app's path for a model's detail page. */
export function modelPath(model: ModelRef): string {
  return `/models/${encodeURIComponent(model.namespace)}/${encodeURIComponent(model.name)}`;
}
