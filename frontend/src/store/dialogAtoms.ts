import { atom } from "jotai";

import type { ApiKey, ModelRef } from "@/lib/types";

/**
 * Which modal dialog is currently open, plus the data it needs. Modeled as a
 * single discriminated union so only one dialog can be open at a time.
 */
export type DialogState =
  | { type: "none" }
  /** `model` picks the model up front, as Model detail does. */
  | { type: "create"; model?: ModelRef }
  /** `model` is the key's model, when the app knows its namespace. */
  | { type: "created"; clientId: string; apiKey: string; model?: ModelRef }
  | { type: "revoke"; key: ApiKey }
  | { type: "rename"; key: ApiKey };

export const dialogAtom = atom<DialogState>({ type: "none" });
