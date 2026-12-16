import { describe, expect, it } from 'vitest'
import { costNote, failedAfterAllowed } from '@/usage/components/verdict'

describe('failedAfterAllowed', () => {
  // The verdict is the gateway's (allowed, truncated…); a provider that then
  // fails is a different thing, shown apart from both success and a block.
  it('is a request the gateway let through whose upstream failed', () => {
    expect(failedAfterAllowed({ verdict: 'allowed', status: 503 })).toBe(true)
    expect(failedAfterAllowed({ verdict: 'truncated', status: 429 })).toBe(true)
    expect(failedAfterAllowed({ verdict: 'allowed', status: 200 })).toBe(false)
    expect(failedAfterAllowed({ verdict: 'blocked', status: 403 })).toBe(false) // the gateway's refusal, red already
    expect(failedAfterAllowed({ verdict: 'throttled', status: 429 })).toBe(false)
    expect(failedAfterAllowed({ verdict: 'allowed', status: 503, inFlight: true })).toBe(false)
  })
})

describe('costNote', () => {
  const r = { verdict: 'allowed' as const, costUsd: 0.002, inFlight: false, resolvedModel: 'mock/small', backend: 'selfhosted' }

  it('says what pricing needs only for an allowed request with no cost', () => {
    expect(costNote({ ...r, costUsd: null })).toMatch(/^mock\/small on selfhosted has no price.*selfhosted in openmeter\.modelResources/)
    expect(costNote(r)).toMatch(/^Priced at OpenMeter's prices in effect now/)
  })

  // The server never prices these, so their cost is null too.
  it('gives refused and truncated requests their own note', () => {
    expect(costNote({ ...r, verdict: 'blocked', costUsd: null })).toBe('Blocked before the upstream call: nothing was billed.')
    expect(costNote({ ...r, verdict: 'throttled', costUsd: null })).toBe('Throttled before the upstream call: nothing was billed.')
    expect(costNote({ ...r, verdict: 'truncated', costUsd: null })).toBe('No token counts, so this request has no cost.')
  })

  it('waits for an open stream', () => {
    expect(costNote({ ...r, costUsd: null, inFlight: true })).toBe('Priced when the stream ends and usage arrives.')
  })
})
