/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

export type FetchVersion = () => Promise<unknown>
export type VersionErrorCode =
  | 'INVALID_VERSION_RESPONSE'
  | 'VERSION_UNREACHABLE'
  | 'INVALID_STATUS_URL'

export class VersionCheckError extends Error {
  constructor(
    public readonly code: VersionErrorCode,
    message: string
  ) {
    super(message)
    this.name = 'VersionCheckError'
  }
}

export interface VersionStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

export interface WebVersionEnvironment {
  document: {
    visibilityState: string
    addEventListener(type: 'visibilitychange', listener: () => void): void
    removeEventListener(type: 'visibilitychange', listener: () => void): void
  }
  serviceWorker?: { getRegistrations(): Promise<Array<{ unregister(): Promise<boolean> }>> }
  caches?: { keys(): Promise<string[]>; delete(key: string): Promise<boolean> }
  reload(): void
  setInterval(callback: () => void, ms: number): unknown
  clearInterval(handle: unknown): void
}

export interface PersistentMismatch {
  statusPageUrl: string
  serverBuildId: string
  clientBuildId: string
}

export interface WebVersionCheckOptions {
  buildId: string
  fetchVersion: FetchVersion
  statusPageUrl: string
  storage: VersionStorage
  onPersistentMismatch(mismatch: PersistentMismatch): void
  onError?(error: VersionCheckError): void
  intervalMs?: number
  allowInsecure?: boolean
  environment?: WebVersionEnvironment
}

export type WebCheckOutcome = 'current' | 'reloading' | 'persistent-mismatch' | 'error'

export const VERSION_RELOADS_KEY = 'nomido:version-reloads'
export const MAX_VERSION_RELOADS = 2

const DEFAULT_INTERVAL_MS = 600_000
const BUILD_ID_RE = /^[A-Za-z0-9._-]{1,128}$/
const SEMVER_RE = /^\d{1,6}\.\d{1,6}\.\d{1,6}$/
const UNREACHABLE_MESSAGE = 'Unable to fetch version metadata'
const INVALID_RESPONSE_MESSAGE = 'Invalid version response payload'
const INVALID_STATUS_URL_MESSAGE = 'Invalid status page URL'

interface VersionPayload {
  web_build_id: string
  version: string
  min_mobile_version: string
  api_level: number
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function parseIpv4Octets(hostname: string): [number, number, number, number] | null {
  const parts = hostname.split('.')
  if (parts.length !== 4) return null
  const octets: number[] = []
  for (const part of parts) {
    if (!/^\d{1,3}$/.test(part)) return null
    const num = Number(part)
    if (num < 0 || num > 255) return null
    octets.push(num)
  }
  return [octets[0], octets[1], octets[2], octets[3]]
}

function isLoopbackOrRfc1918Host(hostname: string): boolean {
  const normalized = hostname.trim().toLowerCase().replace(/^\[|\]$/g, '')
  if (!normalized) return false
  if (normalized === 'localhost' || normalized === '::1' || normalized === '0:0:0:0:0:0:0:1') {
    return true
  }
  // Handle IPv4-mapped IPv6 loopback (WHATWG URL normalizes ::ffff:127.0.0.1 to ::ffff:7f00:1)
  if (normalized.startsWith('::ffff:7f')) {
    return /^::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}$/.test(normalized)
  }
  const octets = parseIpv4Octets(normalized)
  if (!octets) return false
  const [a, b] = octets
  if (a === 127) return true
  if (a === 10) return true
  if (a === 172 && b >= 16 && b <= 31) return true
  if (a === 192 && b === 168) return true
  return false
}

function validateStatusPageUrl(rawUrl: string, allowInsecure: boolean): string {
  if (typeof rawUrl !== 'string' || !rawUrl.trim()) {
    throw new VersionCheckError('INVALID_STATUS_URL', INVALID_STATUS_URL_MESSAGE)
  }
  let parsed: URL
  try {
    parsed = new URL(rawUrl)
  } catch {
    throw new VersionCheckError('INVALID_STATUS_URL', INVALID_STATUS_URL_MESSAGE)
  }
  if (parsed.protocol === 'https:') {
    return parsed.toString()
  }
  if (parsed.protocol === 'http:' && allowInsecure && isLoopbackOrRfc1918Host(parsed.hostname)) {
    return parsed.toString()
  }
  throw new VersionCheckError('INVALID_STATUS_URL', INVALID_STATUS_URL_MESSAGE)
}

function createDefaultEnvironment(): WebVersionEnvironment {
  return {
    document: globalThis.document,
    serviceWorker:
      typeof globalThis.navigator !== 'undefined' && globalThis.navigator.serviceWorker
        ? {
            getRegistrations: async () =>
              Array.from(await globalThis.navigator.serviceWorker.getRegistrations())
          }
        : undefined,
    caches:
      typeof globalThis.caches !== 'undefined' && globalThis.caches
        ? {
            keys: () => globalThis.caches.keys(),
            delete: (key: string) => globalThis.caches.delete(key)
          }
        : undefined,
    reload: () => globalThis.location.reload(),
    setInterval: (callback: () => void, ms: number) => globalThis.setInterval(callback, ms),
    clearInterval: (handle: unknown) =>
      globalThis.clearInterval(handle as ReturnType<typeof setInterval>)
  }
}

function parseVersionPayload(value: unknown): VersionPayload | null {
  if (!isPlainRecord(value)) return null
  const { web_build_id, version, min_mobile_version, api_level } = value
  if (typeof web_build_id !== 'string' || !BUILD_ID_RE.test(web_build_id)) return null
  if (typeof version !== 'string' || !SEMVER_RE.test(version)) return null
  if (typeof min_mobile_version !== 'string' || !SEMVER_RE.test(min_mobile_version)) return null
  if (typeof api_level !== 'number' || !Number.isSafeInteger(api_level) || api_level < 0) {
    return null
  }
  return { web_build_id, version, min_mobile_version, api_level }
}

function parseStoredReloadCount(raw: string | null, serverBuildId: string): number {
  if (raw === null) return 0
  try {
    const parsed: unknown = JSON.parse(raw)
    if (!isPlainRecord(parsed)) return 0
    if (parsed.build !== serverBuildId) return 0
    if (
      typeof parsed.count !== 'number' ||
      !Number.isSafeInteger(parsed.count) ||
      parsed.count < 0
    ) {
      return 0
    }
    return parsed.count
  } catch {
    return 0
  }
}

/** Returns true only for HTTP 426 responses with `{ error: 'CLIENT_OUTDATED' }`. */
export function isClientOutdated(status: number, body: unknown): boolean {
  return status === 426 && isPlainRecord(body) && body.error === 'CLIENT_OUTDATED'
}

/** Polls `/api/version` and coordinates bounded cache-clearing reloads on client/server build mismatches. */
export class WebVersionCheck {
  private readonly buildId: string
  private readonly fetchVersion: FetchVersion
  private readonly statusPageUrl: string
  private readonly storage: VersionStorage
  private readonly onPersistentMismatch: (mismatch: PersistentMismatch) => void
  private readonly onError?: (error: VersionCheckError) => void
  private readonly intervalMs: number
  private readonly env: WebVersionEnvironment

  private started = false
  private intervalHandle: unknown = null
  private hasInterval = false
  private inFlightCheck: Promise<WebCheckOutcome> | null = null
  private readonly reportedMismatchBuilds = new Set<string>()

  constructor(options: WebVersionCheckOptions) {
    this.statusPageUrl = validateStatusPageUrl(options.statusPageUrl, Boolean(options.allowInsecure))
    this.buildId = options.buildId
    this.fetchVersion = options.fetchVersion
    this.storage = options.storage
    this.onPersistentMismatch = options.onPersistentMismatch
    this.onError = options.onError
    this.intervalMs =
      typeof options.intervalMs === 'number' &&
      Number.isFinite(options.intervalMs) &&
      options.intervalMs > 0
        ? options.intervalMs
        : DEFAULT_INTERVAL_MS
    this.env = options.environment ?? createDefaultEnvironment()
  }

  private readonly onVisibilityChange = (): void => {
    if (this.env.document.visibilityState === 'visible') {
      void this.runBackgroundCheck()
    }
  }

  start(): void {
    if (this.started) return
    this.started = true
    void this.runBackgroundCheck()
    this.intervalHandle = this.env.setInterval(() => {
      void this.runBackgroundCheck()
    }, this.intervalMs)
    this.hasInterval = true
    this.env.document.addEventListener('visibilitychange', this.onVisibilityChange)
  }

  stop(): void {
    if (!this.started) return
    this.started = false
    if (this.hasInterval) {
      this.env.clearInterval(this.intervalHandle)
      this.intervalHandle = null
      this.hasInterval = false
    }
    this.env.document.removeEventListener('visibilitychange', this.onVisibilityChange)
  }

  checkNow(): Promise<WebCheckOutcome> {
    if (this.inFlightCheck) {
      return this.inFlightCheck
    }
    const run = this.performCheck().finally(() => {
      if (this.inFlightCheck === run) {
        this.inFlightCheck = null
      }
    })
    this.inFlightCheck = run
    return run
  }

  async handleResponse(status: number, body: unknown): Promise<WebCheckOutcome | null> {
    if (!isClientOutdated(status, body)) {
      return null
    }
    return this.checkNow()
  }

  private async runBackgroundCheck(): Promise<void> {
    try {
      await this.checkNow()
    } catch {
      // Background checks must never produce unhandled rejections.
    }
  }

  private invokeOnError(error: unknown): void {
    if (!this.onError) return
    try {
      this.onError(error as VersionCheckError)
    } catch {
      // Host onError failures must not break version checking.
    }
  }

  private reportPersistentMismatch(serverBuildId: string): 'persistent-mismatch' {
    if (!this.reportedMismatchBuilds.has(serverBuildId)) {
      this.reportedMismatchBuilds.add(serverBuildId)
      try {
        this.onPersistentMismatch({
          statusPageUrl: this.statusPageUrl,
          serverBuildId,
          clientBuildId: this.buildId
        })
      } catch (err) {
        this.invokeOnError(err)
      }
    }
    return 'persistent-mismatch'
  }

  private async clearClientCaches(): Promise<void> {
    if (this.env.serviceWorker) {
      try {
        const registrations = await this.env.serviceWorker.getRegistrations()
        await Promise.allSettled(registrations.map((reg) => reg.unregister()))
      } catch {
        // Ignore service worker cleanup failures before reload.
      }
    }
    if (this.env.caches) {
      try {
        const keys = await this.env.caches.keys()
        await Promise.allSettled(keys.map((key) => this.env.caches!.delete(key)))
      } catch {
        // Ignore cache deletion failures before reload.
      }
    }
  }

  private async performCheck(): Promise<WebCheckOutcome> {
    let rawResponse: unknown
    try {
      rawResponse = await this.fetchVersion()
    } catch {
      this.invokeOnError(new VersionCheckError('VERSION_UNREACHABLE', UNREACHABLE_MESSAGE))
      return 'error'
    }

    const payload = parseVersionPayload(rawResponse)
    if (!payload) {
      this.invokeOnError(
        new VersionCheckError('INVALID_VERSION_RESPONSE', INVALID_RESPONSE_MESSAGE)
      )
      return 'error'
    }

    const serverBuildId = payload.web_build_id
    if (serverBuildId === this.buildId) {
      try {
        this.storage.removeItem(VERSION_RELOADS_KEY)
      } catch {
        // Ignore storage removal errors when builds already match.
      }
      return 'current'
    }

    let rawCounter: string | null
    try {
      rawCounter = this.storage.getItem(VERSION_RELOADS_KEY)
    } catch {
      return this.reportPersistentMismatch(serverBuildId)
    }

    const count = parseStoredReloadCount(rawCounter, serverBuildId)
    if (count >= MAX_VERSION_RELOADS) {
      return this.reportPersistentMismatch(serverBuildId)
    }

    try {
      this.storage.setItem(
        VERSION_RELOADS_KEY,
        JSON.stringify({ build: serverBuildId, count: count + 1 })
      )
    } catch {
      return this.reportPersistentMismatch(serverBuildId)
    }

    await this.clearClientCaches()
    try {
      this.env.reload()
    } catch (err) {
      this.invokeOnError(err)
    }
    return 'reloading'
  }
}
