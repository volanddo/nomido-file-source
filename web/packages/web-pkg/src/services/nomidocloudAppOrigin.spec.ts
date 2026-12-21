/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import {
  APP_ORIGIN_HOSTS,
  CANONICAL_APP_ORIGIN_HOST,
  isAppOriginHost,
  isNomidoInternalPath,
  probeAppOriginSession,
  readAppOriginHomeId,
  resolveHomeStatusUrl,
  scopeStorageKey
} from './nomidocloudAppOrigin'

function createMockResponse(
  status: number,
  body: unknown,
  contentType: string | null = 'application/json'
): Response {
  const headers = new Headers()
  if (contentType !== null) {
    headers.set('content-type', contentType)
  }
  return {
    ok: status >= 200 && status < 300,
    status,
    headers,
    json: async () => {
      if (typeof body === 'string') {
        return JSON.parse(body)
      }
      return body
    }
  } as unknown as Response
}

describe('nomidocloudAppOrigin', () => {
  it('detects canonical and alias app-origin hosts and rejects non-app hosts', () => {
    expect(CANONICAL_APP_ORIGIN_HOST).toBe('file.nomidocloud.com')
    expect(APP_ORIGIN_HOSTS).toEqual(['file.nomidocloud.com', 'file.app.nomidocloud.com'])

    expect(isAppOriginHost('file.nomidocloud.com')).toBe(true)
    expect(isAppOriginHost('FILE.APP.NOMIDOCLOUD.COM')).toBe(true)
    expect(isAppOriginHost(' file.nomidocloud.com ')).toBe(true)

    expect(isAppOriginHost('nomidocloud.com')).toBe(false)
    expect(isAppOriginHost('photo.nomidocloud.com')).toBe(false)
    expect(isAppOriginHost('home.nomidocloud.com')).toBe(false)
    expect(isAppOriginHost('evil-file.nomidocloud.com')).toBe(false)
    expect(isAppOriginHost('file.nomidocloud.com.evil.com')).toBe(false)
    expect(isAppOriginHost('localhost')).toBe(false)
    expect(isAppOriginHost('')).toBe(false)
  })

  it('reads and validates ?home= query parameter and rejects unsafe values', () => {
    expect(readAppOriginHomeId('?home=home-uuid-123&foo=bar')).toBe('home-uuid-123')
    expect(readAppOriginHomeId('home=home-uuid-456')).toBe('home-uuid-456')
    expect(readAppOriginHomeId('')).toBeNull()
    expect(readAppOriginHomeId('?foo=bar')).toBeNull()
    expect(readAppOriginHomeId('?home=   ')).toBeNull()
    expect(readAppOriginHomeId('?home=../escape')).toBeNull()
    expect(readAppOriginHomeId('?home=a/b')).toBeNull()
    expect(readAppOriginHomeId('?home=a%20b')).toBeNull()
  })

  it('scopes storage keys by home_id without double-prefixing', () => {
    expect(scopeStorageKey('oidc.user', 'home-1')).toBe('nomido_home:home-1:oidc.user')
    expect(scopeStorageKey('nomido_home:home-1:oidc.user', 'home-1')).toBe(
      'nomido_home:home-1:oidc.user'
    )
    expect(scopeStorageKey('oidc.user', null)).toBe('oidc.user')
    expect(scopeStorageKey('oidc.user', '../bad')).toBe('oidc.user')
  })

  it('identifies /__nomido/* internal paths and builds Home status URLs', () => {
    expect(isNomidoInternalPath('/__nomido/session')).toBe(true)
    expect(isNomidoInternalPath('/__nomido/sw.js')).toBe(true)
    expect(isNomidoInternalPath('https://file.nomidocloud.com/__nomido/session')).toBe(true)
    expect(isNomidoInternalPath('/api/version')).toBe(false)
    expect(isNomidoInternalPath('/remote.php/dav/files/alice')).toBe(false)

    expect(resolveHomeStatusUrl('home-1')).toBe('https://home.nomidocloud.com/?home=home-1')
    expect(resolveHomeStatusUrl(null)).toBe('https://nomidocloud.com')
  })

  it('probes /__nomido/session with credentials include and no-store and accepts valid file session', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      createMockResponse(200, {
        home_id: 'home-123',
        product_id: 'file',
        token: 'jwt-sso-token',
        expires_in: 300
      })
    )

    const result = await probeAppOriginSession(fetchMock as unknown as typeof fetch)

    expect(fetchMock).toHaveBeenCalledWith('/__nomido/session', {
      method: 'GET',
      credentials: 'include',
      cache: 'no-store',
      headers: { Accept: 'application/json' }
    })
    expect(result).toEqual({
      status: 'authenticated',
      session: {
        home_id: 'home-123',
        product_id: 'file',
        token: 'jwt-sso-token',
        expires_in: 300
      }
    })
  })

  it('returns unauthenticated on 401 NOT_SIGNED_IN without falling back', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      createMockResponse(401, {
        error: 'NOT_SIGNED_IN',
        home_id: 'home-123',
        message: 'Sign in on Nomidocloud'
      })
    )

    const result = await probeAppOriginSession(fetchMock as unknown as typeof fetch)

    expect(result).toEqual({
      status: 'unauthenticated',
      homeId: 'home-123',
      message: 'Sign in on Nomidocloud'
    })
  })

  it('fails closed on non-JSON, malformed JSON, wrong product_id, empty fields, or network error', async () => {
    const htmlFetch = vi
      .fn()
      .mockResolvedValue(createMockResponse(200, '<html>SPA</html>', 'text/html'))
    expect((await probeAppOriginSession(htmlFetch as unknown as typeof fetch)).status).toBe('error')

    const badJsonFetch = vi.fn().mockResolvedValue(createMockResponse(200, '{not-json'))
    expect((await probeAppOriginSession(badJsonFetch as unknown as typeof fetch)).status).toBe(
      'error'
    )

    const wrongProductFetch = vi.fn().mockResolvedValue(
      createMockResponse(200, {
        home_id: 'home-123',
        product_id: 'photo',
        token: 'tok',
        expires_in: 300
      })
    )
    expect((await probeAppOriginSession(wrongProductFetch as unknown as typeof fetch)).status).toBe(
      'error'
    )

    const emptyTokenFetch = vi.fn().mockResolvedValue(
      createMockResponse(200, {
        home_id: 'home-123',
        product_id: 'file',
        token: '   ',
        expires_in: 300
      })
    )
    expect((await probeAppOriginSession(emptyTokenFetch as unknown as typeof fetch)).status).toBe(
      'error'
    )

    const emptyHomeFetch = vi.fn().mockResolvedValue(
      createMockResponse(200, {
        home_id: '',
        product_id: 'file',
        token: 'tok',
        expires_in: 300
      })
    )
    expect((await probeAppOriginSession(emptyHomeFetch as unknown as typeof fetch)).status).toBe(
      'error'
    )

    const networkErrFetch = vi.fn().mockRejectedValue(new Error('offline'))
    expect((await probeAppOriginSession(networkErrFetch as unknown as typeof fetch)).status).toBe(
      'error'
    )
  })

  it.each([
    ['string "3600"', '3600'],
    ['zero', 0],
    ['negative', -1]
  ])('never authenticates when expires_in is %s', async (_label, expiresIn) => {
    const fetchMock = vi.fn().mockResolvedValue(
      createMockResponse(200, {
        home_id: 'home-123',
        product_id: 'file',
        token: 'tok',
        expires_in: expiresIn
      })
    )
    const result = await probeAppOriginSession(fetchMock as unknown as typeof fetch)
    expect(result.status).not.toBe('authenticated')
    expect(result.status).toBe('error')
  })

  it('maps 401 with a non-NOT_SIGNED_IN error code to error, not unauthenticated', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValue(createMockResponse(401, { error: 'FORBIDDEN', home_id: 'home-123' }))
    const result = await probeAppOriginSession(fetchMock as unknown as typeof fetch)
    expect(result.status).toBe('error')
  })
})
