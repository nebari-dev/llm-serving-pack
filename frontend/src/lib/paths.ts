import type { ModelRef } from "@/lib/types";

/** The app's path for a model's detail page. */
export function modelPath(model: ModelRef): string {
  return `/models/${encodeURIComponent(model.namespace)}/${encodeURIComponent(model.name)}`;
}

/** The admin path for a model's health page. The kind is in it, since an LLMModel and a PassthroughModel may share a name. */
export function adminModelPath(model: ModelRef & { kind: string }): string {
  return `/admin/models/${encodeURIComponent(model.kind.toLowerCase())}/${encodeURIComponent(model.namespace)}/${encodeURIComponent(model.name)}`;
}

/** The Limits page's path for one person's spend and limit. */
export function personPath(subject: string): string {
  return `/admin/limits/people/${encodeURIComponent(subject)}`;
}
