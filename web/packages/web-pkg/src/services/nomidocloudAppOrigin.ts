/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

export const CANONICAL_APP_ORIGIN_HOST = 'file.nomidocloud.com'
export const APP_ORIGIN_HOSTS: readonly string[] = [
  'file.nomidocloud.com',
  'file.app.nomidocloud.com'
]
export const HOME_STATUS_ORIGIN = 'https://home.nomidocloud.com/'
export const PORTAL_ORIGIN = 'https://nomidocloud.com'
export const APP_ORIGIN_SESSION_PATH = '/__nomido/session'

export interface AppOriginSession {
  home_id: string
  product_id: 'file'
  token: string
  expires_in: number
}

export type AppOriginSessionResult =
  | { status: 'authenticated'; session: AppOriginSession }
  | { status: 'unauthenticated'; homeId: string | null; message: string }
  | { status: 'error'; homeId: string | null; message: string }

function normalizeHomeId(raw: unknown): string | null {
  if (typeof raw !== 'string') return null
  const trimmed = raw.trim()
  if (!trimmed || trimmed === '.' || trimmed === '..' || /[\s/?#\\]/.test(trimmed)) return null
  return trimmed
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

/** Returns true when running on (or passed) a Nomidocloud File app-origin hostname. */
export function isAppOriginHost(hostname?: string): boolean {
  const target =
    typeof hostname === 'string'
      ? hostname
      : typeof window !== 'undefined'
        ? window.location?.hostname
        : undefined
  return typeof target === 'string' && APP_ORIGIN_HOSTS.includes(target.trim().toLowerCase())
}

/** Reads and validates the `home` query parameter from a search string or `window.location.search`. */
export function readAppOriginHomeId(search?: string): string | null {
  const rawSearch =
    typeof search === 'string'
      ? search
      : typeof window !== 'undefined'
        ? (window.location?.search ?? '')
        : ''
  if (!rawSearch) return null
  const params = new URLSearchParams(rawSearch.startsWith('?') ? rawSearch.slice(1) : rawSearch)
  return normalizeHomeId(params.get('home'))
}

/** Scopes a browser storage key by `home_id` so Home sessions remain isolated on shared app origins. */
export function scopeStorageKey(key: string, homeId: string | null): string {
  const normalized = normalizeHomeId(homeId)
  if (!normalized) return key
  const prefix = `nomido_home:${normalized}:`
  return key.startsWith(prefix) ? key : `${prefix}${key}`
}

/** Builds the Hub Home status URL when a Home ID is known, or the Nomidocloud portal root otherwise. */
export function resolveHomeStatusUrl(homeId?: string | null): string {
  const normalized = normalizeHomeId(homeId)
  if (!normalized) return PORTAL_ORIGIN
  const url = new URL(HOME_STATUS_ORIGIN)
  url.searchParams.set('home', normalized)
  return url.toString()
}

/** Returns true if the URL or path targets reserved `/__nomido/*` shell endpoints. */
export function isNomidoInternalPath(urlOrPath: string): boolean {
  const trimmed = urlOrPath.trim()
  if (!trimmed) return false
  let pathname = trimmed
  try {
    pathname = new URL(trimmed, 'https://app.invalid').pathname
  } catch {
    pathname = trimmed.split(/[?#]/)[0] || ''
  }
  const normalized = pathname.replace(/\/{2,}/g, '/')
  return normalized === '/__nomido' || normalized.startsWith('/__nomido/')
}

/** Probes same-origin `/__nomido/session` and fails closed on non-JSON, malformed, or non-file payloads. */
export async function probeAppOriginSession(
  fetchImpl?: typeof fetch
): Promise<AppOriginSessionResult> {
  const fallbackHomeId = readAppOriginHomeId()
  const fetcher =
    fetchImpl ?? (typeof globalThis.fetch === 'function' ? globalThis.fetch : undefined)
  if (!fetcher)
    return { status: 'error', homeId: fallbackHomeId, message: 'Fetch API is unavailable' }

  let response: Response
  try {
    response = await fetcher(APP_ORIGIN_SESSION_PATH, {
      method: 'GET',
      credentials: 'include',
      cache: 'no-store',
      headers: { Accept: 'application/json' }
    })
  } catch (err) {
    return {
      status: 'error',
      homeId: fallbackHomeId,
      message: err instanceof Error ? err.message : 'Network error probing /__nomido/session'
    }
  }

  const contentType = response.headers?.get?.('content-type') ?? ''
  if (!contentType.toLowerCase().includes('application/json')) {
    return {
      status: 'error',
      homeId: fallbackHomeId,
      message: `Unexpected content-type '${contentType || 'missing'}' from ${APP_ORIGIN_SESSION_PATH}`
    }
  }

  let payload: unknown
  try {
    payload = await response.json()
  } catch {
    return {
      status: 'error',
      homeId: fallbackHomeId,
      message: `Failed to parse JSON from ${APP_ORIGIN_SESSION_PATH}`
    }
  }
  if (!isRecord(payload)) {
    return {
      status: 'error',
      homeId: fallbackHomeId,
      message: `Invalid JSON object from ${APP_ORIGIN_SESSION_PATH}`
    }
  }

  const payloadHomeId = normalizeHomeId(payload.home_id)
  const contextHomeId = payloadHomeId ?? fallbackHomeId
  const errorCode =
    typeof payload.error === 'string'
      ? payload.error
      : typeof payload.code === 'string'
        ? payload.code
        : ''
  const serverMessage =
    typeof payload.message === 'string' && payload.message.trim()
      ? payload.message.trim()
      : undefined

  if (response.status === 401) {
    if (!errorCode || errorCode === 'NOT_SIGNED_IN') {
      return {
        status: 'unauthenticated',
        homeId: contextHomeId,
        message: serverMessage ?? 'Sign in to Nomidocloud to continue'
      }
    }
    return {
      status: 'error',
      homeId: contextHomeId,
      message: serverMessage ?? `Unauthorized response from ${APP_ORIGIN_SESSION_PATH}`
    }
  }

  if (!response.ok) {
    return {
      status: 'error',
      homeId: contextHomeId,
      message:
        serverMessage ?? `Unexpected status ${response.status} from ${APP_ORIGIN_SESSION_PATH}`
    }
  }

  const productId = typeof payload.product_id === 'string' ? payload.product_id.trim() : ''
  const token = typeof payload.token === 'string' ? payload.token.trim() : ''
  const expiresIn = payload.expires_in
  if (
    !payloadHomeId ||
    productId !== 'file' ||
    !token ||
    typeof expiresIn !== 'number' ||
    !Number.isFinite(expiresIn) ||
    expiresIn <= 0
  ) {
    return {
      status: 'error',
      homeId: contextHomeId,
      message: `Invalid session payload from ${APP_ORIGIN_SESSION_PATH}`
    }
  }

  return {
    status: 'authenticated',
    session: { home_id: payloadHomeId, product_id: 'file', token, expires_in: expiresIn }
  }
}
