import { describe, it, expect } from 'vitest'
import { authApi } from './auth'

// A JWT whose payload carries the tenant_id claim. Only the payload
// segment matters here — the client never verifies the signature.
function jwtWithTenant(tenantId: string): string {
  const payload = btoa(JSON.stringify({ tenant_id: tenantId, sub: 'u-1' }))
  return `header.${payload}.signature`
}

describe('authApi.extractAuthInfo', () => {
  it('carries the refresh token through — the 401 interceptor needs it', () => {
    const info = authApi.extractAuthInfo({
      data: {
        access_token: jwtWithTenant('t-1'),
        refresh_token: 'refresh-me',
        expires_in: 900,
        token_type: 'Bearer',
        user: { id: 'u-1', email: 'a@b.test', role: 'owner' },
      },
    })

    expect(info.token).toBeTruthy()
    expect(info.refreshToken).toBe('refresh-me')
    expect(info.userId).toBe('u-1')
    expect(info.tenantId).toBe('t-1')
  })

  it('works the same for the register response shape', () => {
    const info = authApi.extractAuthInfo({
      data: {
        access_token: jwtWithTenant('t-2'),
        refresh_token: 'refresh-me-too',
        expires_in: 900,
        token_type: 'Bearer',
        tenant: { id: 't-2', name: 'Acme', slug: 'acme', plan: 'free' },
        user: { id: 'u-2', email: 'c@d.test', role: 'owner' },
      },
    })

    expect(info.refreshToken).toBe('refresh-me-too')
    expect(info.userId).toBe('u-2')
    expect(info.tenantId).toBe('t-2')
  })

  it('falls back to an empty tenant id when the claim is missing', () => {
    const info = authApi.extractAuthInfo({
      data: {
        access_token: 'header.notbase64.signature',
        refresh_token: 'r',
        expires_in: 900,
        token_type: 'Bearer',
        user: { id: 'u-3', email: 'e@f.test', role: 'owner' },
      },
    })

    expect(info.tenantId).toBe('')
  })
})
