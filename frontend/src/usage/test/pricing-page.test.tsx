import { act, cleanup, render, screen, within } from '@testing-library/react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import type { Pricing } from '@/usage/data/catalog'
import App from './app'

// Api-shaped: one model with no price, one resource with no feature, one priced.
const pricing: Pricing = {
  from: 0,
  to: 1,
  models: [
    { resource: 'openrouter', model: 'mistral/new-model', provider: 'openrouter', requests: 9, tokens: 900, spendUsd: 0, unpriced: 9, reason: 'no_price', price: null },
    { resource: 'qwen3-32b', model: 'Qwen/Qwen3-32B', provider: '', requests: 4, tokens: 400, spendUsd: 0, unpriced: 3, reason: 'no_feature', price: null },
    {
      resource: 'bedrock',
      model: 'amazon.nova-2-lite',
      provider: 'bedrock',
      requests: 20,
      tokens: 2000,
      spendUsd: 1.5,
      unpriced: 0,
      price: { source: 'manual', effectiveFrom: Date.UTC(2026, 11, 1, 12), perMillionUsd: { input: 0.33, output: 2.75 } },
    },
  ],
}

let answer: Pricing | null = pricing
vi.mock('@/usage/state/live', async (orig) => ({
  ...(await orig<typeof import('@/usage/state/live')>()),
  useLive: (path: string | null, initial: unknown) => ({
    data: path === null ? (answer ?? initial) : initial,
    loaded: true,
    reload: () => {},
  }),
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
  answer = pricing
})

async function open() {
  window.history.pushState({}, '', '/usage/pricing')
  render(<App />)
  await act(async () => {})
}

describe('Pricing page', () => {
  it('says what would price each model with no price', async () => {
    await open()
    const noPrice = screen.getByRole('region', { name: 'No price' })
    const items = within(noPrice).getAllByRole('listitem')
    expect(items).toHaveLength(2)

    expect(items[0].textContent).toContain('OpenMeter has no price for mistral/new-model under openrouter')
    const priceValues = within(items[0]).getByRole('figure', { name: 'Values to price mistral/new-model' })
    expect(priceValues.textContent).toContain('prices:')
    expect(priceValues.textContent).toContain('provider: openrouter')
    expect(priceValues.textContent).toContain('model: mistral/new-model')

    expect(items[1].textContent).toContain('qwen3-32b has no priced feature')
    const featureValues = within(items[1]).getByRole('figure', { name: 'Values to price Qwen/Qwen3-32B' })
    expect(featureValues.textContent).toContain('modelResources:')
    expect(featureValues.textContent).toContain('name: qwen3-32b')
    expect(items[1].textContent).toContain('3 of 4 requests with no price')
  })

  it('lists the prices that apply, per million tokens', async () => {
    await open()
    const rows = within(screen.getByRole('table', { name: 'Model prices' })).getAllByRole('row')
    expect(rows).toHaveLength(2)
    const nova = rows[1].textContent ?? ''
    expect(nova).toContain('amazon.nova-2-lite')
    expect(nova).toContain('$0.33')
    expect(nova).toContain('$2.75')
    expect(nova).toContain('Manual')
    expect(nova).toContain('since Dec 1, 2026')
    expect(nova).toContain('$1.50')
  })

  it('says when every model has a price', async () => {
    answer = { ...pricing, models: pricing.models.filter((m) => m.price) }
    await open()
    expect(screen.getByText('Every model served in the last 30 days has a price.')).toBeTruthy()
  })
})
