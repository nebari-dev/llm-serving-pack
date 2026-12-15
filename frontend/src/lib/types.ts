// Shapes returned by the key-manager API (key-manager/internal/api/handler.go).

/** GET /api/me */
export interface CurrentUser {
  username: string;
  name: string;
  email: string;
  groups: string[];
  /** True when the key manager's admin routes answer this person. Absent from an older key manager. */
  admin?: boolean;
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
  /**
   * The start of the hour (last 48 hours) or UTC day of the key's last
   * request. Null when it has none since `LastUsed.since`, or last use is not
   * tracked or can't be read just now; missing from an older key manager.
   */
  lastUsedAt?: string | null;
  /** When the key stops working (RFC 3339); missing when it never expires. */
  expiresAt?: string | null;
  /** The creator's OIDC subject; missing for keys minted before it was recorded. */
  creatorSubject?: string;
  /** For a key with no creatorSubject, the subject inferred from the creator's username. */
  inferredSubject?: string;
}

/**
 * How the key lists' `lastUsedAt` reads: null when last use is not tracked
 * (usage tracking off). With `available` false OpenMeter could not be read
 * just now, so every `lastUsedAt` is unknown.
 */
export type LastUsed = { available: boolean; since: string | null } | null;

/** GET /api/keys. `lastUsed` is missing from an older key manager. */
export interface KeysResponse {
  keys: ApiKey[] | null;
  lastUsed?: LastUsed;
}

/** One key in GET /api/admin/keys. */
export interface AdminKey extends ApiKey {
  /** When the owner was last seen signed in; null when not within `OwnerSeen.maxAgeDays`, or unknown. */
  ownerSeenAt: string | null;
}

/** GET /api/admin/keys' `ownerSeen`: null when owner records are not kept. */
export type OwnerSeen = { available: boolean; maxAgeDays: number } | null;

export interface AdminKeysResponse {
  keys: AdminKey[] | null;
  lastUsed: LastUsed;
  ownerSeen: OwnerSeen;
}

/** POST /api/keys request body */
export interface CreateKeyInput {
  modelName: string;
  description: string;
  /** When the key stops working (RFC 3339); leave out for a key that never expires. */
  expiresAt?: string;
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

/**
 * One person's spend this month against the limit their recorded groups give
 * them (GET /api/limits/spend). `recorded` is false when the key manager has
 * no record of their groups; `refusals` is null when it could not be read.
 */
export interface PersonSpend {
  subject: string;
  username: string;
  spent: string;
  limit: string | null;
  source: LimitSource;
  group: string;
  over: boolean;
  recorded: boolean;
  refusals: number | null;
}

/** GET /api/limits/spend */
export interface PeopleSpend {
  periodStart: string;
  resetsAt: string;
  currency: string;
  people: PersonSpend[];
}

/** GET /api/limits/spend/{subject}: one person's spend, limit and why. */
export interface PersonDetail extends PersonSpend {
  periodStart: string;
  resetsAt: string;
  currency: string;
  groups: string[];
  groupsRecordedAt: string | null;
  personalLimit: DefaultLimit | null;
  groupLimits: GroupLimit[];
  defaultLimit: DefaultLimit | null;
}

/** One limit checker pod's counts since it started (its GET /status). */
export interface CheckerStatus {
  pod: string;
  startedAt: string;
  checks: number;
  refusals: number;
  failOpen: Record<string, number> | null;
  spendAgeSeconds: number | null;
}

/** GET /api/limits/checkers */
export interface CheckerReport {
  pods: { address: string; status: CheckerStatus | null; error?: string }[];
  totals: {
    checks: number;
    refusals: number;
    failOpen: Record<string, number>;
    since: string | null;
  };
}

/** One entry of a model's status.conditions, from GET /api/admin/models. */
export interface ModelCondition {
  type: string;
  status: "True" | "False" | "Unknown" | string;
  reason: string;
  message: string;
  /** ISO time of the last change, or null when the operator left it unset. */
  lastTransitionTime: string | null;
}

/** Raw entry from GET /api/admin/models (camelCase JSON). */
export interface RawModelHealth {
  kind: "LLMModel" | "PassthroughModel" | string;
  namespace: string;
  name: string;
  modelIds: string[] | null;
  provider: string;
  public: boolean;
  groups: string[] | null;
  phase: string;
  readyReplicas: number;
  desiredReplicas: number;
  modelSize: string;
  generation: number;
  observedGeneration: number;
  createdAt: string | null;
  /** Newest change first. */
  conditions: ModelCondition[] | null;
}

/** A model with its health, for admins. It is a {@link Model}, so the status helpers apply. */
export interface ModelHealth extends Model {
  kind: "LLMModel" | "PassthroughModel";
  modelSize: string;
  generation: number;
  observedGeneration: number;
  createdAt: string | null;
  /** Newest change first. */
  conditions: ModelCondition[];
}

/** GET /api/usage/me: the caller's own spend this month. Amounts are decimal strings in `currency`. */
export interface MyUsage {
  subject: string;
  periodStart: string;
  resetsAt: string;
  currency: string;
  total: string;
  /** Most spent first. `model` is "" for usage with no model recorded. */
  byModel: { model: string; spent: string }[];
  /**
   * Most spent first. `clientId` "" is calls made with a sign-in token rather
   * than a key; `description`, `modelName` and `namespace` are "" for a key
   * that no longer exists.
   */
  byKey: {
    clientId: string;
    description: string;
    modelName: string;
    namespace: string;
    spent: string;
  }[];
  /** Null when the install does not record agents. `agent` "" is untagged calls. */
  byAgent: { agent: string; spent: string }[] | null;
}
