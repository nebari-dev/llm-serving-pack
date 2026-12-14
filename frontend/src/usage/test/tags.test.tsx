import { cleanup, render } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { ReceiptTags } from '@/usage/components/receipt-drawer'
import { type Receipt, seedReceipts } from '@/usage/data/catalog'
import { appendTagParams, tagFiltersOf, tagLabel } from '@/usage/lib/tags'
import { mockSpendView, spendDims, spendPath, trafficHref } from '@/usage/pages/spend-data'
import { matches, queryString, type Filters } from '@/usage/state/traffic-feed'

afterEach(() => cleanup())

const noFilters = (): Filters => ({ key: [], team: [], project: [], model: [], verdict: [], surface: [], agent: [], instance: [], user: [] })
const window_ = { since: 0, before: null }

describe('spend grouping', () => {
  it.each(['api', 'mock'] as const)('offers surface, agent and instance in %s mode', (mode) => {
    const values = spendDims(mode).map((d) => d.value)
    expect(values).toEqual(expect.arrayContaining(['surface', 'agent', 'instance']))
  })

  it('sends each filter as a repeated parameter, with the grouping', () => {
    const path = spendPath('7d', 'surface', { surface: ['chat', 'app'], agent: ['pi'], instance: ['i-1'], user: ['a@acme.dev'] })
    const q = new URL(path, 'http://x').searchParams
    expect(path.startsWith('/spend?')).toBe(true)
    expect(q.get('by')).toBe('surface')
    expect(q.getAll('surface')).toEqual(['chat', 'app'])
    expect(q.getAll('agent')).toEqual(['pi'])
    expect(q.getAll('instance')).toEqual(['i-1'])
    expect(q.getAll('user')).toEqual(['a@acme.dev'])
  })

  it('sends the untagged group as an empty value', () => {
    expect(new URL(spendPath('24h', 'team', { surface: [''] }), 'http://x').searchParams.getAll('surface')).toEqual([''])
  })
})

describe('mock spend data', () => {
  it('has chat/pi and app/pi rows, and one dollar row each for a user grouped by surface with agent=pi', () => {
    const user = 'priya@acme.dev'
    const view = mockSpendView('30d', 'surface', { agent: ['pi'], user: [user] })
    const rows = Object.fromEntries(view.rows.map((r) => [r.id, r.spendUsd]))
    expect(Object.keys(rows).sort()).toEqual(['app', 'chat'])
    expect(rows.chat).toBeGreaterThan(0)
    expect(rows.app).toBeGreaterThan(0)
  })

  it('shows untagged usage as its own named group, never an empty label', () => {
    const view = mockSpendView('30d', 'agent')
    const untagged = view.rows.find((r) => r.id === '')
    expect(untagged?.label).toBe('untagged')
    expect(view.rows.every((r) => r.label !== '')).toBe(true)
    expect(Object.values(view.trend.labels)).not.toContain('')
  })

  it('narrows rows but not the month figures', () => {
    const all = mockSpendView('30d', 'surface')
    const some = mockSpendView('30d', 'surface', { surface: ['chat'] })
    expect(some.rows.map((r) => r.id)).toEqual(['chat'])
    expect(some.period).toEqual(all.period)
  })

  it('splits spend by tag without changing the total', () => {
    const total = (by: 'team' | 'surface') => mockSpendView('30d', by).rows.reduce((a, r) => a + r.spendUsd, 0)
    expect(total('surface')).toBeCloseTo(total('team'), 6)
  })
})

describe('drill to traffic', () => {
  const row = { id: 'chat', label: 'chat', spendUsd: 1, prevSpendUsd: 0, requests: 1, tokens: 1 }
  it('carries the row and the active filters, replacing a filter on the grouped dimension', () => {
    const href = trafficHref('surface', row, { surface: ['app'], agent: ['pi'], user: ['a'] })
    const q = new URL(href ?? '', 'http://x').searchParams
    expect(q.getAll('surface')).toEqual(['chat'])
    expect(q.getAll('agent')).toEqual(['pi'])
    expect(q.getAll('user')).toEqual(['a'])
  })

  it('maps the person grouping to the user filter', () => {
    const href = trafficHref('person', { ...row, id: 'a@acme.dev' }, { user: ['b'], agent: ['pi'] })
    const q = new URL(href ?? '', 'http://x').searchParams
    expect(q.getAll('user')).toEqual(['a@acme.dev'])
    expect(q.getAll('agent')).toEqual(['pi'])
    expect(q.has('person')).toBe(false)
  })

  it('drills the untagged group as an empty value', () => {
    const href = trafficHref('agent', { ...row, id: '' })
    expect(new URL(href ?? '', 'http://x').searchParams.getAll('agent')).toEqual([''])
  })
})

describe('tag filters in the URL', () => {
  it('round-trips through the query string', () => {
    const f = { surface: ['chat'], agent: ['pi', ''], instance: [], user: ['u'] }
    expect(tagFiltersOf(appendTagParams(new URLSearchParams(), f))).toEqual(f)
  })

  it('labels the empty value', () => {
    expect(tagLabel('')).toBe('untagged')
    expect(tagLabel('pi')).toBe('pi')
  })
})

describe('traffic filters', () => {
  it('reach the receipts, count and stream query', () => {
    const q = queryString({ ...noFilters(), surface: ['chat'], agent: ['pi'], instance: ['i-1'], user: ['a'] }, null)
    expect(q.getAll('surface')).toEqual(['chat'])
    expect(q.getAll('agent')).toEqual(['pi'])
    expect(q.getAll('instance')).toEqual(['i-1'])
    expect(q.getAll('user')).toEqual(['a'])
  })

  it('filter the mock receipts, with untagged as the empty value', () => {
    const tagged = seedReceipts.filter((r) => r.surface === 'chat' && r.agent === 'pi')
    expect(tagged.length).toBeGreaterThan(0)
    const hit = (f: Partial<Filters>) => seedReceipts.filter((r) => matches(r, { ...noFilters(), ...f }, window_))
    expect(hit({ surface: ['chat'], agent: ['pi'] })).toEqual(tagged)
    const untagged = hit({ surface: [''] })
    expect(untagged.length).toBeGreaterThan(0)
    expect(untagged.every((r) => !r.surface)).toBe(true)
    expect(hit({ user: ['priya@acme.dev'] }).every((r) => r.actor === 'priya@acme.dev')).toBe(true)
  })

  it('mock receipts include chat/pi and app/pi', () => {
    const kinds = new Set(seedReceipts.map((r) => `${r.surface}/${r.agent}`))
    expect(kinds).toContain('chat/pi')
    expect(kinds).toContain('app/pi')
  })
})

describe('receipt tags', () => {
  const show = (r: Pick<Receipt, 'surface' | 'agent' | 'instance'>) => render(<dl><ReceiptTags r={r} /></dl>).container.textContent
  it('shows surface, agent and instance', () => {
    expect(show({ surface: 'app', agent: 'pi', instance: 'inst-1' })).toBe('Surfaceapp' + 'Agentpi' + 'Instanceinst-1')
  })

  it('says untagged when a receipt has none', () => {
    expect(show({})).toBe('Sourceuntagged')
  })
})
