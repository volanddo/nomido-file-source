/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

export const DEFAULT_FILE_PORT = 8090
export const DEFAULT_LAN_PROBE_TIMEOUT_MS = 2500
export const PLAINTEXT_CONSENT_STORAGE_KEY = 'nomidocloud_plaintext_http_consent_hosts'

const DEFAULT_DISCOVERY_HOSTS = ['localhost', '127.0.0.1', 'nomido.local', 'synology.local'] as const

export interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem?(key: string): void
}

export interface LanHealthPayload {
  status: string
  features: Record<string, unknown>
  [key: string]: unknown
}

export type LanProbeResult =
  | { ok: true; url: string; features: Record<string, unknown>; payload: LanHealthPayload }
  | { ok: false; url: string; reason: string }

export interface ProbeLanHealthOptions {
  fetchImpl?: typeof fetch
  timeoutMs?: number
}

export interface DiscoverLanServerOptions extends ProbeLanHealthOptions {
  storedUrl?: string | null
  customCandidates?: readonly string[]
}

function stripIpv6Brackets(host: string): string {
  const trimmed = host.trim().toLowerCase()
  return trimmed.startsWith('[') && trimmed.endsWith(']') ? trimmed.slice(1, -1) : trimmed
}

function isIpv4Loopback(host: string): boolean {
  const parts = host.split('.')
  if (parts.length !== 4) return false
  const octets = parts.map((part) => (/^\d{1,3}$/.test(part) ? Number(part) : -1))
  return octets[0] === 127 && octets.every((octet) => octet >= 0 && octet <= 255)
}

/** Returns true if the hostname refers to a loopback interface (localhost, 127.0.0.0/8, ::1). */
export function isLoopbackHost(host: string): boolean {
  const normalized = stripIpv6Brackets(host)
  if (!normalized) return false
  if (
    normalized === 'localhost' ||
    normalized.endsWith('.localhost') ||
    normalized === '::1' ||
    normalized === '0:0:0:0:0:0:0:1'
  ) {
    return true
  }
  return isIpv4Loopback(normalized)
}

function parseUrlSafely(rawUrl: string): URL | null {
  try {
    return new URL(rawUrl.trim())
  } catch {
    return null
  }
}

/** Returns true only when the URL uses plaintext http:// to a non-loopback host. */
export function isPlaintextNonLoopbackHttpUrl(rawUrl: string): boolean {
  const parsed = parseUrlSafely(rawUrl)
  return Boolean(parsed && parsed.protocol === 'http:' && !isLoopbackHost(parsed.hostname))
}

/** Raised when plaintext HTTP is attempted against a non-loopback host without user consent. */
export class PlaintextTransportError extends Error {
  readonly url: string
  readonly host: string

  constructor(url: string, message?: string) {
    const host = parseUrlSafely(url)?.hostname ?? ''
    super(
      message ??
        `Plaintext HTTP transport to non-loopback host (${host || url}) requires explicit user consent.`
    )
    this.name = 'PlaintextTransportError'
    this.url = url
    this.host = host
  }
}

export function createDefaultStorage(): StorageLike {
  if (typeof globalThis !== 'undefined' && 'localStorage' in globalThis && globalThis.localStorage) {
    return globalThis.localStorage
  }
  const memory = new Map<string, string>()
  return {
    getItem: (key) => memory.get(key) ?? null,
    setItem: (key, value) => {
      memory.set(key, value)
    },
    removeItem: (key) => {
      memory.delete(key)
    }
  }
}

function normalizeConsentHost(urlOrHost: string): string {
  const trimmed = urlOrHost.trim()
  if (!trimmed) return ''
  const parsed = parseUrlSafely(trimmed)
  if (parsed) return stripIpv6Brackets(parsed.hostname)
  return stripIpv6Brackets(trimmed.split('/')[0].split(':')[0])
}

/** Tracks explicit per-host user acknowledgement for plaintext HTTP LAN connections. */
export class NomidocloudPlaintextConsentStore {
  private readonly storage: StorageLike
  private readonly storageKey: string

  constructor(storage?: StorageLike, storageKey: string = PLAINTEXT_CONSENT_STORAGE_KEY) {
    this.storage = storage ?? createDefaultStorage()
    this.storageKey = storageKey
  }

  private readHosts(): Set<string> {
    try {
      const raw = this.storage.getItem(this.storageKey)
      if (!raw) return new Set<string>()
      const parsed = JSON.parse(raw)
      if (!Array.isArray(parsed)) return new Set<string>()
      return new Set(parsed.filter((e): e is string => typeof e === 'string' && e.length > 0))
    } catch {
      return new Set<string>()
    }
  }

  private writeHosts(hosts: Set<string>): void {
    this.storage.setItem(this.storageKey, JSON.stringify(Array.from(hosts)))
  }

  hasConsent(rawUrl: string): boolean {
    if (!isPlaintextNonLoopbackHttpUrl(rawUrl)) return true
    const host = normalizeConsentHost(rawUrl)
    return host ? this.readHosts().has(host) : false
  }

  grantConsent(urlOrHost: string): void {
    const host = normalizeConsentHost(urlOrHost)
    if (!host) return
    const hosts = this.readHosts()
    hosts.add(host)
    this.writeHosts(hosts)
  }

  revokeConsent(urlOrHost: string): void {
    const host = normalizeConsentHost(urlOrHost)
    if (!host) return
    const hosts = this.readHosts()
    hosts.delete(host)
    this.writeHosts(hosts)
  }

  assertConsented(rawUrl: string): void {
    if (isPlaintextNonLoopbackHttpUrl(rawUrl) && !this.hasConsent(rawUrl)) {
      throw new PlaintextTransportError(rawUrl)
    }
  }

  clear(): void {
    if (this.storage.removeItem) {
      this.storage.removeItem(this.storageKey)
    } else {
      this.storage.setItem(this.storageKey, '[]')
    }
  }
}

function appendCandidate(
  rawEntry: string,
  httpsCandidates: string[],
  httpCandidates: string[],
  seen: Set<string>
): void {
  const trimmed = rawEntry.trim().replace(/\/+$/, '')
  if (!trimmed) return

  const pushUnique = (target: string[], candidate: string) => {
    const normalized = candidate.replace(/\/+$/, '')
    if (!seen.has(normalized)) {
      seen.add(normalized)
      target.push(normalized)
    }
  }

  if (trimmed.startsWith('https://')) {
    const parsed = parseUrlSafely(trimmed)
    if (parsed) pushUnique(httpsCandidates, parsed.origin)
    return
  }

  if (trimmed.startsWith('http://')) {
    const parsed = parseUrlSafely(trimmed)
    if (parsed) {
      const portSegment = parsed.port ? `:${parsed.port}` : `:${DEFAULT_FILE_PORT}`
      pushUnique(httpsCandidates, `https://${parsed.hostname}${portSegment}`)
      pushUnique(httpCandidates, parsed.origin)
    }
    return
  }

  const hasExplicitPort = /^\[[^\]]+\]:\d+$/.test(trimmed) || /^[^:]+:\d+$/.test(trimmed)
  const hostWithPort = hasExplicitPort ? trimmed : `${trimmed}:${DEFAULT_FILE_PORT}`
  pushUnique(httpsCandidates, `https://${hostWithPort}`)
  pushUnique(httpCandidates, `http://${hostWithPort}`)
}

/** Builds deduplicated LAN discovery candidates with all https:// URLs prioritized before http://. */
export function buildLanDiscoveryCandidates(
  storedUrl?: string | null,
  customCandidates: readonly string[] = []
): string[] {
  const httpsCandidates: string[] = []
  const httpCandidates: string[] = []
  const seen = new Set<string>()

  if (storedUrl) appendCandidate(storedUrl, httpsCandidates, httpCandidates, seen)
  for (const candidate of customCandidates) {
    appendCandidate(candidate, httpsCandidates, httpCandidates, seen)
  }
  for (const host of DEFAULT_DISCOVERY_HOSTS) {
    appendCandidate(host, httpsCandidates, httpCandidates, seen)
  }
  return [...httpsCandidates, ...httpCandidates]
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

/** Probes GET <baseUrl>/health with a short timeout and validates status === 'ok' and object features. */
export async function probeLanHealth(
  baseUrl: string,
  options: ProbeLanHealthOptions = {}
): Promise<LanProbeResult> {
  const normalizedUrl = baseUrl.trim().replace(/\/+$/, '')
  const fetchFn = options.fetchImpl ?? globalThis.fetch
  if (!fetchFn) {
    return { ok: false, url: normalizedUrl, reason: 'fetch implementation is unavailable' }
  }

  const timeoutMs = options.timeoutMs ?? DEFAULT_LAN_PROBE_TIMEOUT_MS
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), timeoutMs)

  try {
    const response = await fetchFn(`${normalizedUrl}/health`, {
      method: 'GET',
      headers: { Accept: 'application/json' },
      signal: controller.signal
    })
    if (response.status !== 200) {
      return { ok: false, url: normalizedUrl, reason: `HTTP ${response.status}` }
    }
    const data: unknown = await response.json()
    if (!isPlainRecord(data) || data.status !== 'ok' || !isPlainRecord(data.features)) {
      return { ok: false, url: normalizedUrl, reason: 'Invalid health payload' }
    }
    return {
      ok: true,
      url: normalizedUrl,
      features: data.features,
      payload: data as LanHealthPayload
    }
  } catch (error) {
    const reason = error instanceof Error ? error.message : 'LAN health probe failed'
    return { ok: false, url: normalizedUrl, reason }
  } finally {
    clearTimeout(timer)
  }
}

/** Probes LAN discovery candidates in priority order and returns the first healthy server. */
export async function discoverLanServer(
  options: DiscoverLanServerOptions = {}
): Promise<Extract<LanProbeResult, { ok: true }> | null> {
  const candidates = buildLanDiscoveryCandidates(options.storedUrl, options.customCandidates)
  for (const candidate of candidates) {
    const result = await probeLanHealth(candidate, {
      fetchImpl: options.fetchImpl,
      timeoutMs: options.timeoutMs
    })
    if (result.ok) return result
  }
  return null
}
