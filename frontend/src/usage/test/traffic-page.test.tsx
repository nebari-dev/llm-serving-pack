import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import App from './app'
import { seedReceipts, session } from '@/usage/data/catalog'
import { type Filters, queryString } from '@/usage/state/traffic-feed'

const seen: Filters[] = []
vi.mock('@/usage/state/traffic-feed', async (orig) => ({
  ...(await orig<typeof import('@/usage/state/traffic-feed')>()),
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
    window.history.pushState({}, '', '/usage/traffic')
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

// The server says whether its meters have the tag dimensions (GET /session
// features.tagDimensions); the mock session has them on.
describe('Traffic page by tag dimensions', () => {
  afterEach(() => {
    session.features = { tagDimensions: true }
  })

  async function open(url: string) {
    window.history.pushState({}, '', url)
    render(<App />)
    await act(async () => {})
  }

  it('with them on, offers the tag and user filters and passes them to the feed', async () => {
    await open('/usage/traffic?surface=chat&user=a')
    expect(screen.getByRole('button', { name: /^Surface/ })).toBeTruthy()
    expect(screen.getByRole('textbox', { name: 'Add user filter' })).toBeTruthy()
    expect(seen.at(-1)?.surface).toEqual(['chat'])
    expect(seen.at(-1)?.user).toEqual(['a'])
  })

  it('with them off, shows none of them and a URL naming them changes nothing', async () => {
    session.features = { tagDimensions: false }
    await open('/usage/traffic?surface=chat&agent=pi&instance=i&user=a')
    expect(screen.queryByRole('button', { name: /^Surface/ })).toBeNull()
    expect(screen.queryByRole('textbox', { name: /filter/i })).toBeNull()
    const f = seen.at(-1)
    expect([f?.surface, f?.agent, f?.instance, f?.user]).toEqual([[], [], [], []])
    expect(queryString(f!, null).toString()).toBe('')
  })

  it('shows a receipt\'s Source line only with them on', async () => {
    const id = seedReceipts.find((r) => !r.surface && !r.agent && !r.instance)!.id
    await open(`/usage/traffic?receipt=${id}`)
    expect(document.body.textContent).toContain('Sourceuntagged')
    cleanup()
    session.features = { tagDimensions: false }
    await open(`/usage/traffic?receipt=${id}`)
    expect(screen.getByRole('dialog')).toBeTruthy()
    expect(document.body.textContent).not.toContain('Source')
    expect(document.body.textContent).not.toContain('untagged')
  })
})
