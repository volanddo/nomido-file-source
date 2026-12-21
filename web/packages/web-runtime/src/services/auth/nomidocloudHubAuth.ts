import type { NomidocloudEntitlementDto } from '@opencloud-eu/web-pkg'

export interface HubLoginResponse {
  user_id?: string
  username?: string
  email?: string
  api_key?: string
  session_token?: string
  token?: string
  requires_2fa?: boolean
  temp_token?: string
  two_factor_method?: string
}

export interface HubSsoTokenResponse {
  token: string
  expires_in: number
}

export interface HubSsoExchangeUser {
  id: string
  email?: string
  display_name?: string
  displayName?: string
  role?: string
}

export interface HubSsoExchangeResponse {
  access_token: string
  token_type?: string
  expires_in?: number
  user?: HubSsoExchangeUser
  entitlement?: NomidocloudEntitlementDto
}

export class NomidocloudHubAuthError extends Error {
  public readonly status: number
  public readonly code: string

  constructor(message: string, status = 0, code = '') {
    super(message)
    this.name = 'NomidocloudHubAuthError'
    this.status = status
    this.code = code
  }
}

export function normalizeBaseUrl(rawUrl: string, label = 'URL'): string {
  const trimmed = rawUrl.trim()
  if (!trimmed) {
    throw new NomidocloudHubAuthError(`${label} is required`)
  }
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    throw new NomidocloudHubAuthError(`Invalid ${label}`)
  }
  if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') {
    throw new NomidocloudHubAuthError(`${label} must use http or https`)
  }
  return trimmed.replace(/\/+$/, '')
}

async function postJson<T>(
  url: string,
  body: Record<string, unknown>,
  headers: Record<string, string> = {}
): Promise<T> {
  const response = await fetch(url, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      ...headers
    },
    body: JSON.stringify(body)
  })

  if (!response.ok) {
    let message = `Request failed (${response.status})`
    let code = ''
    try {
      const payload = (await response.json()) as { error?: string; message?: string }
      if (payload?.message) {
        message = payload.message
      } else if (payload?.error) {
        message = payload.error
      }
      if (payload?.error) {
        code = payload.error
      }
    } catch {
      // ignore non-JSON error body
    }
    throw new NomidocloudHubAuthError(message, response.status, code)
  }

  return (await response.json()) as T
}

export function extractHubSessionToken(res: HubLoginResponse): string {
  return res.api_key || res.session_token || res.token || ''
}

export async function loginWithHub(
  hubUrl: string,
  email: string,
  password: string
): Promise<HubLoginResponse> {
  const baseUrl = normalizeBaseUrl(hubUrl, 'Hub URL')
  const trimmedEmail = email.trim()
  if (!trimmedEmail || !password) {
    throw new NomidocloudHubAuthError('Email and password are required')
  }
  return postJson<HubLoginResponse>(`${baseUrl}/api/account/login`, {
    email: trimmedEmail,
    username: trimmedEmail,
    password
  })
}

export async function verifyHubTwoFactor(
  hubUrl: string,
  tempToken: string,
  code: string
): Promise<HubLoginResponse> {
  const baseUrl = normalizeBaseUrl(hubUrl, 'Hub URL')
  const trimmedCode = code.trim()
  if (!tempToken.trim() || !trimmedCode) {
    throw new NomidocloudHubAuthError('Verification code is required')
  }
  return postJson<HubLoginResponse>(`${baseUrl}/api/auth/2fa/verify`, {
    temp_token: tempToken,
    code: trimmedCode
  })
}

export async function requestHubTwoFactorEmailFallback(
  hubUrl: string,
  tempToken: string
): Promise<{ message?: string }> {
  const baseUrl = normalizeBaseUrl(hubUrl, 'Hub URL')
  if (!tempToken.trim()) {
    throw new NomidocloudHubAuthError('Two-factor challenge token is required')
  }
  return postJson<{ message?: string }>(`${baseUrl}/api/auth/2fa/login/fallback-email`, {
    temp_token: tempToken
  })
}

export async function requestHubSsoToken(
  hubUrl: string,
  hubSessionToken: string,
  targetNas: string
): Promise<HubSsoTokenResponse> {
  const baseUrl = normalizeBaseUrl(hubUrl, 'Hub URL')
  const token = hubSessionToken.trim()
  if (!token) {
    throw new NomidocloudHubAuthError('Hub session token is required')
  }
  return postJson<HubSsoTokenResponse>(
    `${baseUrl}/api/family/sso-token`,
    {
      target_nas: targetNas.trim(),
      product: 'file'
    },
    {
      Authorization: `Bearer ${token}`
    }
  )
}

export async function exchangeHubSsoToken(
  serverUrl: string,
  ssoToken: string
): Promise<HubSsoExchangeResponse> {
  const baseUrl = normalizeBaseUrl(serverUrl, 'Server URL')
  if (!ssoToken.trim()) {
    throw new NomidocloudHubAuthError('SSO token is required')
  }
  return postJson<HubSsoExchangeResponse>(`${baseUrl}/api/auth/hub-sso`, {
    token: ssoToken
  })
}
