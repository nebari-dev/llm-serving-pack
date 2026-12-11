import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import App from '@/App'
import { spendCsv } from '@/lib/csv'
import type { SpendView } from '@/data/catalog'

// Api-shaped data: the server sends untagged usage as id "" with an empty label.
const view: SpendView = {
  range: '24h',
  by: 'surface',
  from: 0,
  to: 1,
  prevFrom: 0,
  rows: [
    { id: 'chat', label: 'chat', spendUsd: 3, prevSpendUsd: 1, requests: 3, tokens: 30 },
    { id: '', label: '', spendUsd: 2, prevSpendUsd: 1, requests: 2, tokens: 20 },
  ],
  trend: {
    bucketMs: 86_400_000,
    points: [{ t: Date.UTC(2026, 0, 2), values: { chat: 3, '': 2 } }],
    order: ['chat', ''],
    labels: { chat: 'chat', '': '' },
  },
  period: { periodStart: 0, periodEnd: 2, monthToDateUsd: 5, trailingDailyUsd: 1, trailingDays: 7, remainingDays: 1, projectedUsd: 6 },
}

const paths: (string | null)[] = []
vi.mock('@/state/live', async (orig) => ({
  ...(await orig<typeof import('@/state/live')>()),
  useLive: (path: string | null, initial: unknown) => {
    paths.push(path)
    return { data: path?.startsWith('/spend') ? view : initial, loaded: true, reload: () => {} }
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
afterEach(() => cleanup())

async function open(url: string) {
  window.history.pushState({}, '', url)
  render(<App />)
  await act(async () => {})
}

describe('Spend page with api-shaped untagged usage', () => {
  it('names the untagged group in the table, the legend and the CSV', async () => {
    await open('/spend?by=surface&view=breakdown')
    const table = screen.getByRole('table', { name: /spend by surface/i })
    expect(table.textContent).toContain('untagged')
    expect(screen.getByRole('button', { name: 'Open receipts for untagged' })).toBeTruthy()
    cleanup()
    await open('/spend?by=surface')
    expect(document.body.textContent).toContain('untagged')
    expect(spendCsv(view).split('\n').some((l) => l.startsWith('untagged,'))).toBe(true)
  })

  it('says the month figures are the whole tenant when a filter is on, and not otherwise', async () => {
    await open('/spend?surface=chat')
    expect(document.body.textContent).toContain('Whole tenant, not filtered.')
    cleanup()
    await open('/spend')
    expect(document.body.textContent).not.toContain('Whole tenant, not filtered.')
  })

  it('keeps the grouping and the tab in the URL', async () => {
    await open('/spend?by=agent&view=breakdown')
    expect(screen.getByRole('tab', { name: 'Breakdown' }).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('table', { name: /spend by agent/i })).toBeTruthy()
  })

  it('exports a filtered view under a filtered name', async () => {
    const urls: string[] = []
    const names: string[] = []
    URL.createObjectURL = () => 'blob:x'
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      names.push(this.download)
    })
    await open('/spend?surface=chat')
    fireEvent.click(screen.getByRole('button', { name: /export csv/i }))
    expect(names).toEqual(['spend-team-24h-filtered.csv'])
    click.mockRestore()
    void urls
  })
})
