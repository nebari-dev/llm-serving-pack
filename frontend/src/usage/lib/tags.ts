// The surface, agent, instance and user filters that Spend and Traffic share.
// They are repeatable URL parameters, any-of within one name and all of them
// together, exactly as the server reads them. An empty value is the
// untagged group: usage with no tag, or from before tags existed.

import { keyLabel } from '@/usage/data/catalog'

export const tagDims = ['surface', 'agent', 'instance', 'user'] as const
export type TagDim = (typeof tagDims)[number]
export type TagFilters = Record<TagDim, string[]>

export const untaggedLabel = 'untagged'

/** What to show for a tag value: the untagged group is never an empty cell. */
export const tagLabel = (v: string) => (v === '' ? untaggedLabel : v)

/** Group-by dimensions whose "" group is untagged usage. */
export const isTagGroupDim = (dim: string) => dim === 'surface' || dim === 'agent' || dim === 'instance'

/** A spend group's name: the server sends the untagged group as id "" with an empty label. */
export function groupName(dim: string, id: string, label: string) {
  if (dim === 'key') return keyLabel(id, label)
  return isTagGroupDim(dim) ? label || tagLabel(id) : label
}

export const tagDimLabels: Record<TagDim, string> = { surface: 'Surface', agent: 'Agent', instance: 'Instance', user: 'User' }

/** The surfaces the product tags calls with. */
export const surfaces = ['chat', 'app', 'job', 'platform']

/** Agents worth suggesting; apps and jobs add their own ids. */
export const knownAgents = ['pi', 'explain', 'suggest', 'draft', 'title', 'palette', 'admin']

export const noTagFilters = (): TagFilters => ({ surface: [], agent: [], instance: [], user: [] })

export function tagFiltersOf(params: URLSearchParams): TagFilters {
  const f = noTagFilters()
  for (const d of tagDims) f[d] = params.getAll(d)
  return f
}

export const hasTagFilter = (f: Partial<TagFilters>) => tagDims.some((d) => (f[d]?.length ?? 0) > 0)

/** Adds each filter as a repeated parameter, in the order the server documents them. */
export function appendTagParams(q: URLSearchParams, f: Partial<TagFilters>) {
  for (const d of tagDims) for (const v of f[d] ?? []) q.append(d, v)
  return q
}
