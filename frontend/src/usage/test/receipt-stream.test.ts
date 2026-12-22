import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Receipt } from '@/usage/data/catalog'
import { receiptStream } from '@/usage/state/app-state'

const { opened, page } = vi.hoisted(() => ({
  opened: [] as { url: string; closed: boolean }[],
  page: { rows: [] as unknown[] },
}))

vi.mock('@/usage/data/catalog', async (orig) => ({
  ...(await orig<typeof import('@/usage/data/catalog')>()),
  dataMode: 'api',
  apiReceipts: async () => ({ rows: page.rows, continueBefore: null }),
}))
vi.mock('@/usage/state/event-stream', () => ({
  openEventStream: (url: string) => {
    const s = { url, closed: false }
    opened.push(s)
    return { close: () => void (s.closed = true) }
  },
}))

const live = () => opened.filter((s) => !s.closed)
const settle = () => new Promise((r) => setTimeout(r, 0))
const tailer = { onReceipts: () => {}, onDropped: () => {} }

describe('the receipt stream', () => {
  beforeEach(async () => {
    await settle()
    expect(live()).toHaveLength(0)
    opened.length = 0
    page.rows = []
  })

  it('closes when its last reader leaves, and opens again for the next', async () => {
    const leave = receiptStream.subscribe(() => {})
    expect(live()).toHaveLength(1)
    leave()
    await settle()
    expect(live()).toHaveLength(0)

    receiptStream.subscribe(() => {})()
    expect(opened).toHaveLength(2)
  })

  it('stays open when one reader replaces another', async () => {
    const first = receiptStream.subscribe(() => {})
    first()
    const second = receiptStream.subscribe(() => {})
    await settle()
    expect(opened).toHaveLength(1)
    expect(live()).toHaveLength(1)
    second()
  })

  it('does not open an unfiltered stream when the person leaves a filtered view', async () => {
    const leave = receiptStream.subscribe(() => {})
    const untail = receiptStream.tail('team=a', tailer)
    expect(live().map((s) => s.url)).toEqual([expect.stringContaining('team=a')])
    const before = opened.length
    untail()
    leave()
    await settle()
    expect(opened).toHaveLength(before)
    expect(live()).toHaveLength(0)
  })

  it('widens the stream when a filtered view closes and another reader stays', async () => {
    const leave = receiptStream.subscribe(() => {})
    receiptStream.tail('team=a', tailer)()
    await settle()
    expect(live()).toHaveLength(1)
    expect(live()[0].url).not.toContain('team=a')
    leave()
  })

  it('loads what it missed while closed', async () => {
    receiptStream.subscribe(() => {})()
    await settle()
    const [old] = receiptStream.getSnapshot()
    page.rows = [{ ...old, id: 'missed', ts: old.ts + 60_000 } satisfies Receipt]
    const leave = receiptStream.subscribe(() => {})
    await settle()
    expect(receiptStream.getSnapshot().map((r) => r.id)).toEqual(['missed'])
    leave()
  })
})
