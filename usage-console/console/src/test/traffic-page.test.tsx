import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import App from '@/App'
import type { Filters } from '@/state/traffic-feed'

const seen: Filters[] = []
vi.mock('@/state/traffic-feed', async (orig) => ({
  ...(await orig<typeof import('@/state/traffic-feed')>()),
  useTrafficFeed: (filters: Filters) => {
    seen.push(filters)
    return { rows: [], loaded: true, loadingOlder: false, reachedEnd: true, loadOlder() {}, count: 0, dropped: 0, sampling: null, wasSampled: false, reload() {} }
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

describe('Traffic untagged filter', () => {
  it('changes the feed filters when untagged is ticked and again when it is cleared', async () => {
    window.history.pushState({}, '', '/traffic')
    render(<App />)
    await act(async () => {})
    expect(seen.at(-1)?.surface).toEqual([])

    const trigger = screen.getByRole('button', { name: /^Surface/ })
    await act(async () => {
      fireEvent.click(trigger)
    })
    await act(async () => {
      fireEvent.click(await screen.findByRole('menuitemcheckbox', { name: 'untagged' }))
    })
    expect(seen.at(-1)?.surface).toEqual([''])

    // The menu stays open after a tick.
    await act(async () => {
      fireEvent.click(await screen.findByRole('menuitemcheckbox', { name: 'untagged' }))
    })
    expect(seen.at(-1)?.surface).toEqual([])
  })
})
