/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { ref, type Ref } from 'vue'
import {
  WebVersionCheck,
  isClientOutdated,
  type FetchVersion,
  type PersistentMismatch,
  type VersionStorage,
  type WebVersionCheckOptions,
  type WebVersionEnvironment
} from './nomidocloudWebVersionCheck'
import {
  isAppOriginHost,
  isNomidoInternalPath,
  readAppOriginHomeId,
  resolveHomeStatusUrl,
  scopeStorageKey
} from './nomidocloudAppOrigin'

declare const __NOMIDOCLOUD_WEB_BUILD_ID__: string | undefined

export const WEB_VERSION_HEADER = 'X-Nomido-Web-Version'

export interface VersionUpdateState {
  outdated: boolean
  message: string
  reason: string
}

export interface InitWebVersionCheckOptions {
  buildId?: string
  onOutdated?: (info: unknown) => void
  fetchVersion?: FetchVersion
  intervalMs?: number
  storage?: VersionStorage
  environment?: WebVersionEnvironment
  statusPageUrl?: string
  allowInsecure?: boolean
}

export const versionUpdateState: Ref<VersionUpdateState> = ref({
  outdated: false,
  message: '',
  reason: ''
})

let activeChecker: WebVersionCheck | null = null
let activeBuildId = ''
let activeOnOutdated: ((info: unknown) => void) | undefined

function resolveScopedVersionStorage(customStorage?: VersionStorage): VersionStorage {
  if (customStorage) return customStorage
  const homeId = readAppOriginHomeId()
  if (typeof window !== 'undefined' && window.sessionStorage) {
    return {
      getItem: (key) => window.sessionStorage.getItem(scopeStorageKey(key, homeId)),
      setItem: (key, value) => window.sessionStorage.setItem(scopeStorageKey(key, homeId), value),
      removeItem: (key) => window.sessionStorage.removeItem(scopeStorageKey(key, homeId))
    }
  }
  const map = new Map<string, string>()
  return {
    getItem: (key) => map.get(key) ?? null,
    setItem: (key, value) => map.set(key, value),
    removeItem: (key) => map.delete(key)
  }
}

function isNonFileNomidoHost(hostname: string): boolean {
  const lower = hostname.trim().toLowerCase()
  return Boolean(
    lower &&
    !isAppOriginHost(lower) &&
    (lower === 'nomidocloud.com' || lower.endsWith('.nomidocloud.com'))
  )
}

function resolveCurrentOrigin(overrideOrigin?: string): string {
  if (overrideOrigin) return overrideOrigin
  if (
    typeof window !== 'undefined' &&
    window.location?.origin &&
    window.location.origin !== 'null'
  ) {
    return window.location.origin
  }
  return ''
}

function shouldAttachVersionHeader(targetUrl?: string, currentOriginOverride?: string): boolean {
  const currentOrigin = resolveCurrentOrigin(currentOriginOverride)
  if (currentOrigin) {
    try {
      if (isNonFileNomidoHost(new URL(currentOrigin).hostname)) return false
    } catch {
      return false
    }
  }
  if (!targetUrl) return true
  const trimmed = targetUrl.trim()
  if (!trimmed || isNomidoInternalPath(trimmed)) return false
  if (!/^(?:[a-z][a-z0-9+.-]*:|\/\/)/i.test(trimmed)) return true

  try {
    const parsed = new URL(trimmed, currentOrigin || 'https://app.invalid')
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return false
    if (isNomidoInternalPath(parsed.pathname) || isNonFileNomidoHost(parsed.hostname)) return false
    return (
      isAppOriginHost(parsed.hostname) || Boolean(currentOrigin && parsed.origin === currentOrigin)
    )
  } catch {
    return false
  }
}

/** Returns the compiled Nomidocloud web build identifier, or an empty string in local dev mode. */
export function getWebBuildId(): string {
  const defined =
    typeof __NOMIDOCLOUD_WEB_BUILD_ID__ === 'string' ? __NOMIDOCLOUD_WEB_BUILD_ID__.trim() : ''
  if (defined) return defined
  const viteEnv =
    typeof import.meta !== 'undefined'
      ? (import.meta as unknown as { env?: Record<string, unknown> }).env?.VITE_WEB_BUILD_ID
      : undefined
  if (typeof viteEnv === 'string' && viteEnv.trim()) return viteEnv.trim()
  return typeof process !== 'undefined' && process.env?.VITE_WEB_BUILD_ID
    ? process.env.VITE_WEB_BUILD_ID.trim()
    : ''
}

/** Attaches `X-Nomido-Web-Version` to app-origin / same-origin File API requests; skips dev, `/__nomido/*`, and non-app origins. */
export function withWebVersionHeader(
  headers: Record<string, string> = {},
  targetUrl?: string,
  options?: { buildId?: string; currentOrigin?: string }
): Record<string, string> {
  const result: Record<string, string> = { ...headers }
  const buildId = (options?.buildId ?? getWebBuildId()).trim()
  if (!buildId || !shouldAttachVersionHeader(targetUrl, options?.currentOrigin)) return result
  result[WEB_VERSION_HEADER] = buildId
  return result
}

/** Starts `/api/version` polling and visibility checks via `nomidocloudWebVersionCheck`; no-op when `buildId` is empty. */
export function initWebVersionCheck(options?: InitWebVersionCheckOptions): void {
  stopWebVersionCheck()
  const buildId = (options?.buildId ?? getWebBuildId()).trim()
  if (!buildId) return

  versionUpdateState.value = { outdated: false, message: '', reason: '' }
  const fetchVersion: FetchVersion =
    options?.fetchVersion ??
    (async () => {
      const response = await globalThis.fetch('/api/version', {
        method: 'GET',
        cache: 'no-store',
        headers: { Accept: 'application/json' }
      })
      if (!response.ok) throw new Error(`Version endpoint returned HTTP ${response.status}`)
      return response.json()
    })

  activeBuildId = buildId
  activeOnOutdated = options?.onOutdated
  activeChecker = new WebVersionCheck({
    buildId,
    fetchVersion,
    statusPageUrl: options?.statusPageUrl ?? resolveHomeStatusUrl(readAppOriginHomeId()),
    storage: resolveScopedVersionStorage(options?.storage),
    intervalMs: options?.intervalMs,
    allowInsecure: options?.allowInsecure,
    environment: options?.environment,
    onPersistentMismatch: (mismatch: PersistentMismatch) => {
      versionUpdateState.value = {
        outdated: true,
        message:
          'A newer version of Nomidocloud File is available. Please reload or check your Home status.',
        reason: 'persistent-mismatch'
      }
      options?.onOutdated?.(mismatch)
    },
    onError: () => {
      // Transient /api/version errors are non-fatal for the active session.
    }
  })
  activeChecker.start()
}

/** Triggers a debounced version check / cache-clearing reload on HTTP `426 CLIENT_OUTDATED`. */
export async function handleVersionOutdatedResponse(status: number, body: unknown): Promise<void> {
  if (!isClientOutdated(status, body) || !activeChecker || !activeBuildId) return
  const outcome = await activeChecker.handleResponse(status, body)
  if (outcome === 'error') {
    const rawMsg =
      typeof body === 'object' && body !== null && 'message' in body
        ? (body as { message?: unknown }).message
        : undefined
    versionUpdateState.value = {
      outdated: true,
      message:
        typeof rawMsg === 'string' && rawMsg.trim()
          ? rawMsg.trim()
          : 'A newer version of Nomidocloud File is available. Please reload to continue.',
      reason: 'client-outdated'
    }
    activeOnOutdated?.(body)
  }
}

export function stopWebVersionCheck(): void {
  activeChecker?.stop()
  activeChecker = null
  activeBuildId = ''
  activeOnOutdated = undefined
}

export function resetWebVersionCheckForTests(): void {
  stopWebVersionCheck()
  versionUpdateState.value = { outdated: false, message: '', reason: '' }
}
