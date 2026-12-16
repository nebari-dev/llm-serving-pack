import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/lib/api', () => ({ authFetch: vi.fn() }))

const json = (body: unknown, ok = true) => ({ ok, status: ok ? 200 : 403, json: async () => body, headers: new Headers() }) as Response

/** The usage API's answers hydrate() needs, and the key manager's key lists. */
function answers(lists: Record<string, Response>) {
  return async (path: string) => {
    if (path in lists) return lists[path]
    if (path.endsWith('/session')) return json({ tenant: { id: 'demo', name: 'demo' }, features: {} })
    return json([])
  }
}

async function load(lists: Record<string, Response>) {
  vi.resetModules()
  vi.stubEnv('VITE_DATA', 'api')
  const { authFetch } = await import('@/lib/api')
  vi.mocked(authFetch).mockImplementation(answers(lists) as typeof authFetch)
  const catalog = await import('./catalog')
  await catalog.hydrate()
  return catalog
}

afterEach(() => {
  vi.unstubAllEnvs()
})

describe('keyLabel', () => {
  it("shows a key admin every key's description, and the id for a key with none", async () => {
    const { keyLabel } = await load({
      '/api/admin/keys': json({ keys: [{ clientId: 'user-a-1', description: 'laptop' }, { clientId: 'user-b-1', description: '' }] }),
    })
    expect(keyLabel('user-a-1')).toBe('laptop')
    expect(keyLabel('user-b-1')).toBe('user-b-1')
    expect(keyLabel('gone', 'gone-name')).toBe('gone-name')
  })

  it("falls back to the person's own keys when they are not a key admin", async () => {
    const { keyLabel } = await load({
      '/api/admin/keys': json('forbidden', false),
      '/api/keys': json({ keys: [{ clientId: 'user-a-1', description: 'laptop' }] }),
    })
    expect(keyLabel('user-a-1')).toBe('laptop')
    expect(keyLabel('user-b-1')).toBe('user-b-1')
  })

  it('shows ids when neither list can be read', async () => {
    const { keyLabel } = await load({ '/api/admin/keys': json('no', false), '/api/keys': json('no', false) })
    expect(keyLabel('user-a-1')).toBe('user-a-1')
  })
})
