// Shapes returned by the key-manager API (key-manager/internal/api/handler.go).

/** GET /api/me */
export interface CurrentUser {
  username: string;
  name: string;
  email: string;
  groups: string[];
}

/**
 * Raw entry from GET /api/models. The Go `ModelInfo` struct carries no JSON
 * tags, so fields serialize with their PascalCase Go names. `useModels`
 * normalizes this into {@link Model}; prefer that everywhere else.
 */
export interface RawModelInfo {
  Name: string;
  Namespace: string;
  ModelName: string;
  Public: boolean;
  Groups: string[] | null;
  Passthrough: boolean;
  Provider: string;
  /** Model ids this entry serves: an LLMModel's name, or a PassthroughModel's declared ids. */
  Models?: string[] | null;
  /** Absent from a key manager older than the readiness fields. */
  Phase?: string;
  ReadyReplicas?: number;
  DesiredReplicas?: number;
}

/**
 * The operator's phase for a model. An LLMModel goes through all of them; a
 * provider (PassthroughModel) is only "Ready" or "Error". "" means the
 * operator has not reported a status yet.
 */
export type ModelPhase =
  | "Pending"
  | "Downloading"
  | "Starting"
  | "Ready"
  | "Degraded"
  | "Error"
  | "";

/** Normalized model the UI works with. */
export interface Model {
  /** The resource's name: the value POSTed as `modelName` when creating a key. */
  name: string;
  namespace: string;
  /** Model ids callers put in a request's `model` field. */
  modelIds: string[];
  /** True for an external provider (PassthroughModel), false for a model the pack serves. */
  passthrough: boolean;
  /** The provider's hostname. Empty for a model the pack serves. */
  provider: string;
  /** True when anyone who is signed in may use the model. */
  public: boolean;
  /** Groups that may use the model when it is not public. */
  groups: string[];
  phase: ModelPhase;
  /** Replica counts for a model the pack serves. Both are 0 for a provider. */
  readyReplicas: number;
  desiredReplicas: number;
}

/** A model by its resource name and namespace, as Model detail's path names it. */
export interface ModelRef {
  namespace: string;
  name: string;
}

/** GET /api/keys */
export interface ApiKey {
  clientId: string;
  creator: string;
  description: string;
  createdAt: string;
  modelName: string;
  namespace: string;
}

/** POST /api/keys request body */
export interface CreateKeyInput {
  modelName: string;
  description: string;
}

/** POST /api/keys response */
export interface CreateKeyResult {
  clientId: string;
  apiKey: string;
}

/** Where a person's effective limit comes from (GET /api/limits/me). */
export type LimitSource = "person" | "group" | "default" | "none";

/** GET /api/limits/me. Amounts are decimal strings; `limit` is null for no limit. */
export interface MyLimit {
  subject: string;
  spent: string;
  limit: string | null;
  source: LimitSource;
  group: string;
  periodStart: string;
  resetsAt: string;
  currency: string;
  over: boolean;
}

export interface DefaultLimit {
  limit: string | null;
}

export interface GroupLimit {
  group: string;
  limit: string | null;
}

export interface PersonLimit {
  subject: string;
  username: string;
  limit: string | null;
}

/** GET /api/limits. `default` is null when no default is stored. */
export interface LimitsList {
  default: DefaultLimit | null;
  groups: GroupLimit[] | null;
  people: PersonLimit[] | null;
}
