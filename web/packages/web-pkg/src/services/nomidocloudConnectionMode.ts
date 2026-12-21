/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import {
  createDefaultStorage,
  discoverLanServer,
  NomidocloudPlaintextConsentStore,
  probeLanHealth,
  type StorageLike
} from './nomidocloudLanDiscovery'
import {
  NomidocloudWebRtcTunnelClient,
  type PeerConnectionFactory,
  type WebRtcRequest,
  type WebRtcResponse,
  type WebSocketFactory
} from './nomidocloudWebRtcTunnel'

export const LOCAL_ONLY_MODE_STORAGE_KEY = 'nomidocloud_local_only_mode'

export type NomidocloudConnectionMode = 'local' | 'webrtc' | 'disconnected'

export interface NomidocloudApiRequest {
  method: string
  path: string
  headers?: Record<string, string>
  body?: string | null
  base64_body?: string
}

export interface NomidocloudApiResponse {
  status: number
  headers?: Record<string, string>
  body?: string | null
  base64_data?: string
  error?: string
}

export interface WebRtcTunnelLike {
  connect(): Promise<void>
  sendRequest(request: Omit<WebRtcRequest, 'id'> & { id?: string }): Promise<WebRtcResponse>
  close(): void
  isConnected(): boolean
}

export interface NomidocloudConnectionModeOptions {
  localUrl?: string | null
  customCandidates?: readonly string[]
  hubUrl?: string
  hubWsUrl?: string
  targetNas?: string
  token?: string
  localOnlyMode?: boolean
  storage?: StorageLike
  consentStore?: NomidocloudPlaintextConsentStore
  fetchImpl?: typeof fetch
  probeTimeoutMs?: number
  webSocketFactory?: WebSocketFactory
  peerConnectionFactory?: PeerConnectionFactory
  tunnelClientFactory?: () => WebRtcTunnelLike
}

function normalizeBaseUrl(rawUrl?: string | null): string | null {
  if (!rawUrl) {
    return null
  }
  const trimmed = rawUrl.trim().replace(/\/+$/, '')
  return trimmed || null
}

function decodeBase64ToBytes(base64: string): Uint8Array<ArrayBuffer> {
  const binary = atob(base64)
  return Uint8Array.from(binary, (char) => char.charCodeAt(0))
}

/**
 * Coordinates connection selection between direct LAN HTTP(S) and Hub-assisted WebRTC tunneling.
 */
export class NomidocloudConnectionModeClient {
  private readonly options: NomidocloudConnectionModeOptions
  private readonly storage: StorageLike
  readonly consentStore: NomidocloudPlaintextConsentStore
  private mode: NomidocloudConnectionMode = 'disconnected'
  private activeLocalUrl: string | null = null
  private tunnel: WebRtcTunnelLike | null = null
  private localOnlyOverride: boolean | undefined

  constructor(options: NomidocloudConnectionModeOptions = {}) {
    this.options = options
    this.storage = options.storage ?? createDefaultStorage()
    this.consentStore = options.consentStore ?? new NomidocloudPlaintextConsentStore(this.storage)
    this.localOnlyOverride = options.localOnlyMode
    if (options.localOnlyMode !== undefined) {
      this.storage.setItem(LOCAL_ONLY_MODE_STORAGE_KEY, String(options.localOnlyMode))
    }
  }

  isLocalOnlyMode(): boolean {
    if (this.localOnlyOverride !== undefined) {
      return this.localOnlyOverride
    }
    return this.storage.getItem(LOCAL_ONLY_MODE_STORAGE_KEY) === 'true'
  }

  setLocalOnlyMode(enabled: boolean): void {
    this.localOnlyOverride = enabled
    this.storage.setItem(LOCAL_ONLY_MODE_STORAGE_KEY, enabled ? 'true' : 'false')
    if (enabled && this.tunnel) {
      this.tunnel.close()
      this.tunnel = null
      if (this.mode === 'webrtc') {
        this.mode = 'local'
        this.activeLocalUrl = normalizeBaseUrl(this.options.localUrl)
      }
    }
  }

  getMode(): NomidocloudConnectionMode {
    return this.mode
  }

  getActiveLocalUrl(): string | null {
    return this.activeLocalUrl
  }

  /**
   * Resolves the active connection mode. Local-only mode never contacts the Hub.
   */
  async initialize(): Promise<NomidocloudConnectionMode> {
    const configuredLocalUrl = normalizeBaseUrl(this.options.localUrl)

    if (this.isLocalOnlyMode()) {
      this.closeTunnel()
      this.activeLocalUrl = configuredLocalUrl
      this.mode = 'local'
      return 'local'
    }

    const fetchImpl = this.options.fetchImpl ?? globalThis.fetch
    if (configuredLocalUrl) {
      const probe = await probeLanHealth(configuredLocalUrl, {
        fetchImpl,
        timeoutMs: this.options.probeTimeoutMs
      })
      if (probe.ok) {
        this.closeTunnel()
        this.activeLocalUrl = probe.url
        this.mode = 'local'
        return 'local'
      }
    } else {
      const discovered = await discoverLanServer({
        customCandidates: this.options.customCandidates,
        fetchImpl,
        timeoutMs: this.options.probeTimeoutMs
      })
      if (discovered) {
        this.closeTunnel()
        this.activeLocalUrl = discovered.url
        this.mode = 'local'
        return 'local'
      }
    }

    const tunnel = this.createTunnelClient()
    try {
      await tunnel.connect()
      this.tunnel = tunnel
      this.activeLocalUrl = null
      this.mode = 'webrtc'
      return 'webrtc'
    } catch (error) {
      tunnel.close()
      this.tunnel = null
      this.mode = 'disconnected'
      throw error
    }
  }

  /**
   * Sends an API request over the active transport, enforcing plaintext HTTP consent on LAN requests.
   */
  async request(req: NomidocloudApiRequest): Promise<NomidocloudApiResponse> {
    if (this.mode === 'local') {
      if (!this.activeLocalUrl) {
        throw new Error('Local server URL is not configured')
      }
      this.consentStore.assertConsented(this.activeLocalUrl)
      const fetchImpl = this.options.fetchImpl ?? globalThis.fetch
      if (!fetchImpl) {
        throw new Error('fetch implementation is unavailable')
      }
      const normalizedPath = req.path.startsWith('/') ? req.path : `/${req.path}`
      const requestBody =
        req.body ?? (req.base64_body !== undefined ? decodeBase64ToBytes(req.base64_body) : undefined)
      const response = await fetchImpl(`${this.activeLocalUrl}${normalizedPath}`, {
        method: req.method,
        headers: req.headers,
        body: requestBody
      })
      const headers: Record<string, string> = {}
      response.headers?.forEach?.((value, key) => {
        headers[key] = value
      })
      const body = typeof response.text === 'function' ? await response.text() : null
      return {
        status: response.status,
        headers,
        body
      }
    }

    if (this.mode === 'webrtc' && this.tunnel) {
      const response = await this.tunnel.sendRequest({
        method: req.method,
        path: req.path,
        headers: req.headers,
        body: req.body,
        ...(req.base64_body !== undefined ? { base64_body: req.base64_body } : {})
      })
      const result: NomidocloudApiResponse = {
        status: response.status,
        headers: response.headers,
        body: response.body ?? null
      }
      if (response.base64_data !== undefined) result.base64_data = response.base64_data
      if (response.error !== undefined) result.error = response.error
      return result
    }

    throw new Error('Nomidocloud connection mode is disconnected; call initialize() first')
  }

  private createTunnelClient(): WebRtcTunnelLike {
    if (this.options.tunnelClientFactory) {
      return this.options.tunnelClientFactory()
    }
    if (!this.options.hubUrl || !this.options.targetNas || !this.options.token) {
      throw new Error('Hub WebRTC configuration (hubUrl, targetNas, token) is required when LAN is unreachable')
    }
    return new NomidocloudWebRtcTunnelClient({
      hubUrl: this.options.hubUrl,
      hubWsUrl: this.options.hubWsUrl,
      targetNas: this.options.targetNas,
      token: this.options.token,
      fetchImpl: this.options.fetchImpl,
      webSocketFactory: this.options.webSocketFactory,
      peerConnectionFactory: this.options.peerConnectionFactory
    })
  }

  private closeTunnel(): void {
    if (this.tunnel) {
      this.tunnel.close()
      this.tunnel = null
    }
  }

  close(): void {
    this.closeTunnel()
    this.activeLocalUrl = null
    this.mode = 'disconnected'
  }
}
