import { cleanup, render } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { ReceiptCost } from '@/usage/components/verdict'

afterEach(() => cleanup())

describe('ReceiptCost', () => {
  const r = { verdict: 'allowed' as const, costUsd: null, inFlight: false }

  // The server never prices these, so their cost is null too.
  it('shows no cost, not "No price", for a request that was not allowed', () => {
    for (const verdict of ['blocked', 'throttled', 'truncated'] as const) {
      const { container } = render(<ReceiptCost r={{ ...r, verdict }} />)
      expect(container.textContent).toBe('-')
      expect(container.querySelector('[aria-label="no cost"]')).not.toBeNull()
      cleanup()
    }
  })

  it('shows "No price" only for an allowed request with no cost', () => {
    expect(render(<ReceiptCost r={r} />).container.textContent).toBe('No price')
  })

  it('shows the cost of a priced request, and a placeholder while it streams', () => {
    expect(render(<ReceiptCost r={{ ...r, costUsd: 0.0021 }} />).container.textContent).toBe('$0.0021')
    cleanup()
    const { container } = render(<ReceiptCost r={{ ...r, inFlight: true }} />)
    expect(container.querySelector('[aria-label="cost pending"]')?.textContent).toBe('-')
  })
})
