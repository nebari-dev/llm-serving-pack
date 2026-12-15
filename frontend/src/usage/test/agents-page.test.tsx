import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import App from './app'
import { session, type SpendView } from '@/usage/data/catalog'

const view = (by: string, rows: SpendView['rows']): SpendView => ({
  range: '24h',
  by: by as SpendView['by'],
  from: 0,
  to: 1,
  prevFrom: 0,
  rows,
  trend: { bucketMs: 86_400_000, points: [], order: [], labels: {} },
  period: { periodStart: 0, periodEnd: 2, monthToDateUsd: 5, trailingDailyUsd: 1, trailingDays: 7, remainingDays: 1, projectedUsd: 6 },
})

const agents = view('agent', [
  { id: '', label: '', spendUsd: 1, prevSpendUsd: 0, requests: 9, tokens: 90 },
  { id: 'explain', label: 'explain', spendUsd: 4, prevSpendUsd: 0, requests: 2, tokens: 400 },
])
const instances = view('instance', [{ id: 'conv-1', label: 'conv-1', spendUsd: 4, prevSpendUsd: 0, requests: 2, tokens: 400 }])

// Api mode, so the page asks GET /spend (mocked below) rather than building mock rows.
vi.mock('@/usage/data/catalog', async (orig) => ({
  ...(await orig<typeof import('@/usage/data/catalog')>()),
  dataMode: 'api',
}))

const paths: (string | null)[] = []
vi.mock('@/usage/state/live', async (orig) => ({
  ...(await orig<typeof import('@/usage/state/live')>()),
  useLive: (path: string | null, initial: unknown) => {
    paths.push(path)
    const data = path?.includes('by=agent') ? agents : path?.includes('by=instance') ? instances : initial
    return { data, loaded: true, reload: () => {} }
  },
}))

beforeAll(() => {
  window.matchMedia ??= ((q: string) => ({ matches: false, media: q, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as unknown as typeof window.matchMedia
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver
})
afterEach(() => {
  cleanup()
  paths.length = 0
})

async function open(url: string) {
  window.history.pushState({}, '', url)
  render(<App />)
  await act(async () => {})
}

describe('Traffic > Agents', () => {
  it('lists agents by spend, untagged included, and opens an agent to its instances', async () => {
    session.features = { tagDimensions: true }
    await open('/usage/traffic/agents')
    const table = screen.getByRole('table', { name: 'Agents' })
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows[0].textContent).toContain('explain')
    expect(rows[1].textContent).toContain('untagged')
    expect(screen.queryByRole('table', { name: 'Instances' })).toBeNull()

    fireEvent.click(within(rows[0]).getByRole('button', { name: /explain/ }))
    await act(async () => {})
    const inst = screen.getByRole('table', { name: 'Instances' })
    expect(inst.textContent).toContain('conv-1')
    expect(paths.some((p) => p?.includes('by=instance') && p.includes('agent=explain'))).toBe(true)
    // An instance's calls open in Traffic with both its agent and instance.
    const calls = within(inst).getByRole('link', { name: 'Calls' })
    expect(calls.getAttribute('href')).toBe('/usage/traffic?agent=explain&instance=conv-1')
  })

  it('is offered from Traffic only with the tag dimensions on', async () => {
    session.features = { tagDimensions: true }
    await open('/usage/traffic')
    expect(screen.getByRole('navigation', { name: 'Traffic views' })).toBeTruthy()
    cleanup()
    session.features = { tagDimensions: false }
    await open('/usage/traffic')
    expect(screen.queryByRole('navigation', { name: 'Traffic views' })).toBeNull()
    cleanup()
    await open('/usage/traffic/agents')
    expect(document.body.textContent).toContain('Agent tags are off on this install')
    expect(paths.every((p) => p === null || !p.includes('by=agent'))).toBe(true)
    session.features = { tagDimensions: true }
  })
})
