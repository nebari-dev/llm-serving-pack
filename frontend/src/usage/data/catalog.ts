// The usage pages' data source. Pages import catalog data from here; which
// data it holds depends on VITE_DATA:
//   api (default): fetched from the usage API by hydrate() before the usage
//                  pages load (see App.tsx), then kept live over its event
//                  stream (see state/app-state)
//   mock:          the seeded fixtures in ./mock, synchronously; for tests and
//                  for working on the pages with no usage API
// Exports are live `let` bindings, so modules that read them at render time,
// or at import time after hydrate(), see the fetched values.
import { authFetch } from '@/lib/api'
import { ago } from '@/usage/lib/format'
import * as mock from './mock'
import type { ApiKey, Model, Project, Receipt, SeriesPoint, SpendPoint, Session, Summary, Team } from './mock'

export type * from './mock'

export const dataMode: 'api' | 'mock' = import.meta.env.VITE_DATA === 'mock' ? 'mock' : 'api'

// The usage API (usage-console/server), which the key manager serves under
// its own /api/v1/ (it passes the request on). "demo" is the API's one tenant.
export const API_BASE = '/api/v1/demo'

/**
 * Whether the server answers the surface, agent and instance groupings, the
 * tag and user filters, and receipt tags (the chart's
 * openmeter.meters.tagDimensions). Off, the console shows none of them.
 * Read at render: the session loads before the pages do.
 */
export const tagDimensionsOn = () => session.features?.tagDimensions === true

/** Mock-mode fixture: how calls split by surface, agent and instance. */
export const tagVariants = mock.tagVariants

export let teams: Team[] = mock.teams
export let models: Model[] = mock.models
export let modelById: Record<string, Model> = mock.modelById
export let keys: ApiKey[] = mock.keys
export let keyById: Record<string, ApiKey> = mock.keyById
/** Every team's projects. */
export let projects: Project[] = mock.projects
export let seedReceipts: Receipt[] = mock.seedReceipts
export let trafficSeries: SeriesPoint[] = mock.trafficSeries
export let spendSeries: SpendPoint[] = mock.spendSeries
export let now: () => number = mock.now
export let session: Session = mock.session
/** Mock-mode fixture for GET /summary. */
export const seedSummary: Summary = mock.summary
/** Mock-mode fixture for GET /pricing. */
export const seedPricing: mock.Pricing = mock.pricing
/** Mock only: the fixtures' one price per model. */
export const seedRates: Record<string, mock.MockModel> | null = dataMode === 'api' ? null : mock.modelById

/** GET `path` under the usage API, as the signed-in person; a failed answer throws its error message. */
async function get(path: string): Promise<Response> {
  const res = await authFetch(API_BASE + path, { headers: { Accept: 'application/json' } })
  if (!res.ok) {
    const body = await res.json().catch(() => null)
    throw new Error(body?.error?.message ?? `${res.status} ${res.statusText}`)
  }
  return res
}

/** GET `path` under the usage API as JSON. */
export async function api<T>(path: string): Promise<T> {
  return (await get(path)).json() as Promise<T>
}

/**
 * GET a page of receipts. `continueBefore` is set when the server stopped
 * looking before it filled the page: older matches may exist before it.
 */
export async function apiReceipts<T>(path: string): Promise<{ rows: T[]; continueBefore: number | null }> {
  const res = await get(path)
  const more = res.headers.get('X-Receipts-Continue-Before')
  return { rows: (await res.json()) as T[], continueBefore: more ? Number(more) : null }
}

/** The control plane sends lastUsedAt (epoch ms); screens show "12s ago". */
export type WireKey = Omit<ApiKey, 'lastUsed'> & { lastUsedAt: number | null }
export const fromWire = (k: WireKey): ApiKey => ({ ...k, lastUsed: k.lastUsedAt ? ago(k.lastUsedAt) : 'never' })

// What each key's owner called it, by key id. The usage API knows a key only
// by its id; the key manager holds the description.
let keyDescriptions: Record<string, string> = {}

/**
 * The name to show for a key: its owner's description where the signed-in
 * person may read it, otherwise `fallback` (the key's id). For display only:
 * filters and links keep using the id, since descriptions repeat.
 */
export const keyLabel = (id: string, fallback: string = id): string => keyDescriptions[id] || fallback

/**
 * Key descriptions from the key manager: everyone's for a key admin
 * (GET /api/admin/keys), otherwise the person's own (GET /api/keys). A failed
 * read leaves the ids showing.
 */
async function loadKeyDescriptions(): Promise<Record<string, string>> {
  for (const path of ['/api/admin/keys', '/api/keys']) {
    try {
      const res = await authFetch(path, { headers: { Accept: 'application/json' } })
      if (!res.ok) continue
      const body = (await res.json()) as { keys?: { clientId: string; description?: string }[] | null }
      return Object.fromEntries((body.keys ?? []).filter((k) => k.description).map((k) => [k.clientId, k.description as string]))
    } catch {
      // Try the next list, then fall back to ids.
    }
  }
  return {}
}

const index = <T,>(xs: T[], id: (x: T) => string) => Object.fromEntries(xs.map((x) => [id(x), x]))

let hydrated: Promise<void> | undefined

/**
 * Loads the catalog from the usage API, once. A no-op in mock mode. A failed
 * load is not kept, so the next call tries again.
 */
export function hydrate(): Promise<void> {
  hydrated ??= load().catch((e: unknown) => {
    hydrated = undefined
    throw e
  })
  return hydrated
}

async function load() {
  if (dataMode !== 'api') return
  session = await api<Session>('/session')
  const [t, pr, m, k, rc, ts, ss, kd] = await Promise.all([
    api<Team[]>('/teams'),
    api<Project[]>('/projects'),
    api<Model[]>('/models'),
    api<WireKey[]>('/keys'),
    api<Receipt[]>('/receipts?limit=240'),
    api<SeriesPoint[]>('/series/traffic?range=24h'),
    api<SpendPoint[]>('/series/spend?days=30'),
    loadKeyDescriptions(),
  ])
  keyDescriptions = kd
  teams = t
  projects = pr
  models = m
  modelById = index(m, (x) => x.id)
  keys = k.map(fromWire)
  keyById = index(keys, (x) => x.id)
  seedReceipts = rc
  trafficSeries = ts
  spendSeries = ss
  const loadedAt = Date.now()
  now = () => loadedAt
}
