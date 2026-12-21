import {
  exchangeHubSsoToken,
  extractHubSessionToken,
  loginWithHub,
  NomidocloudHubAuthError,
  requestHubSsoToken,
  requestHubTwoFactorEmailFallback,
  verifyHubTwoFactor
} from '../../../../src/services/auth/nomidocloudHubAuth'

describe('nomidocloudHubAuth', () => {
  const fetchMock = vi.fn()

  beforeEach(() => {
    fetchMock.mockReset()
    vi.stubGlobal('fetch', fetchMock)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('logs in with Hub credentials via POST /api/account/login', async () => {
    fetchMock.mockResolvedValue({
      ok: true,
      json: async () => ({ user_id: 'u1', api_key: 'hub_key_123', requires_2fa: false })
    })

    const res = await loginWithHub('https://nomidocloud.com/', 'alice@example.com', 'secret')

    expect(fetchMock).toHaveBeenCalledWith('https://nomidocloud.com/api/account/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        email: 'alice@example.com',
        username: 'alice@example.com',
        password: 'secret'
      })
    })
    expect(extractHubSessionToken(res)).toBe('hub_key_123')
  })

  it('returns 2FA challenge including passkey method and verifies code', async () => {
    fetchMock
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          requires_2fa: true,
          temp_token: 'tmp-1',
          two_factor_method: 'passkey'
        })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ message: 'Verification code sent' })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ api_key: 'hub_key_after_2fa' })
      })

    const loginRes = await loginWithHub('https://nomidocloud.com', 'alice@example.com', 'secret')
    expect(loginRes.requires_2fa).toBe(true)
    expect(loginRes.two_factor_method).toBe('passkey')

    await requestHubTwoFactorEmailFallback('https://nomidocloud.com', loginRes.temp_token!)
    expect(fetchMock).toHaveBeenNthCalledWith(
      2,
      'https://nomidocloud.com/api/auth/2fa/login/fallback-email',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ temp_token: 'tmp-1' })
      })
    )

    const verifyRes = await verifyHubTwoFactor(
      'https://nomidocloud.com',
      loginRes.temp_token!,
      '123456'
    )
    expect(fetchMock).toHaveBeenNthCalledWith(
      3,
      'https://nomidocloud.com/api/auth/2fa/verify',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ temp_token: 'tmp-1', code: '123456' })
      })
    )
    expect(extractHubSessionToken(verifyRes)).toBe('hub_key_after_2fa')
  })

  it('requests a product=file SSO token and exchanges it on the server', async () => {
    fetchMock
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ token: 'rs256.jwt.token', expires_in: 300 })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          access_token: 'server-jwt',
          entitlement: { status: 'trial', ent_pro: false, write_allowed: true }
        })
      })

    const sso = await requestHubSsoToken('https://nomidocloud.com', 'hub_key_123', 'my-nas')
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      'https://nomidocloud.com/api/family/sso-token',
      {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: 'Bearer hub_key_123'
        },
        body: JSON.stringify({ target_nas: 'my-nas', product: 'file' })
      }
    )

    const session = await exchangeHubSsoToken('https://nas.local/', sso.token)
    expect(fetchMock).toHaveBeenNthCalledWith(2, 'https://nas.local/api/auth/hub-sso', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ token: 'rs256.jwt.token' })
    })
    expect(session.access_token).toBe('server-jwt')
    expect(session.entitlement?.write_allowed).toBe(true)
  })

  it('rejects unsafe URL schemes and surfaces structured Hub errors', async () => {
    await expect(loginWithHub('javascript:alert(1)', 'a@b.c', 'pw')).rejects.toThrow(
      NomidocloudHubAuthError
    )
    await expect(exchangeHubSsoToken('', 'tok')).rejects.toThrow(NomidocloudHubAuthError)

    fetchMock.mockResolvedValue({
      ok: false,
      status: 401,
      json: async () => ({ error: 'SSO_AUDIENCE_MISMATCH', message: 'Wrong NAS' })
    })

    await expect(exchangeHubSsoToken('https://nas.local', 'bad-tok')).rejects.toMatchObject({
      name: 'NomidocloudHubAuthError',
      status: 401,
      code: 'SSO_AUDIENCE_MISMATCH',
      message: 'Wrong NAS'
    })
  })
})
