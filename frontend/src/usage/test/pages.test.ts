import { describe, expect, it } from 'vitest'
import type { SpendRow } from '@/usage/data/catalog'
import { costPerRequest, spendDims } from '@/usage/pages/spend-data'

describe('spend dimensions', () => {
  it('add Person against a control plane, which can group spend by who made the requests', () => {
    expect(spendDims('api').map((d) => d.value)).toContain('person')
    expect(spendDims('mock').map((d) => d.value)).not.toContain('person')
  })
})

describe('cost per request', () => {
  const row = (r: Partial<SpendRow>): SpendRow => ({ id: 'x', label: 'x', spendUsd: 0, prevSpendUsd: 0, requests: 0, tokens: 0, ...r })

  // A row's 429s and cancelled streams aren't unpriced, so requests can
  // outnumber the unpriced ones with no priced spend at all.
  it('is no price when the row has unpriced requests and no spend, like its spend cell', () => {
    expect(costPerRequest(row({ requests: 2, unpriced: 1 }))).toBeNull()
    expect(costPerRequest(row({ requests: 1, unpriced: 1 }))).toBeNull()
  })

  it('divides spend by the requests it covers', () => {
    expect(costPerRequest(row({ spendUsd: 3, requests: 4, unpriced: 1 }))).toBe(1)
    expect(costPerRequest(row({ spendUsd: 2, requests: 4 }))).toBe(0.5)
    expect(costPerRequest(row({}))).toBe(0)
  })
})
