/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { isLoopbackHost } from './nomidocloudLanDiscovery'

export const WEBRTC_MAX_CHUNKS = 8192
export const WEBRTC_MIN_ICE_TTL_SECONDS = 300
export const WEBRTC_MAX_ICE_TTL_SECONDS = 86400
export const WEBRTC_DEFAULT_STUN_PORT = 3478
export const WEBRTC_DEFAULT_REQUEST_TIMEOUT_MS = 30000

export interface WebRtcChunkFrame { type: 'chunk'; id: string; seq: number; total: number; data: string }
export interface WebRtcRequest {
  id: string
  method: string
  path: string
  headers?: Record<string, string>
  body?: string | null
  base64_body?: string
}
export interface WebRtcResponse {
  id: string
  status: number
  headers?: Record<string, string>
  body?: string | null
  base64_data?: string
  error?: string
}
export interface HubIceServer { urls: string | string[]; username?: string; credential?: string }

export interface WebSocketLike {
  readonly readyState: number
  send(data: string): void
  close(code?: number, reason?: string): void
  onopen: ((event: unknown) => void) | null
  onmessage: ((event: { data: unknown }) => void) | null
  onerror: ((event: unknown) => void) | null
  onclose: ((event: unknown) => void) | null
}

export interface RtcDataChannelLike {
  readonly label: string
  readonly readyState: string
  send(data: string): void
  close(): void
  onopen: ((event: unknown) => void) | null
  onmessage: ((event: { data: unknown }) => void) | null
  onerror: ((event: unknown) => void) | null
  onclose: ((event: unknown) => void) | null
}

export interface RtcPeerConnectionLike {
  createDataChannel(label: string, options?: RTCDataChannelInit): RtcDataChannelLike
  createOffer(): Promise<RTCSessionDescriptionInit>
  setLocalDescription(description: RTCSessionDescriptionInit): Promise<void>
  setRemoteDescription(description: RTCSessionDescriptionInit): Promise<void>
  addIceCandidate(candidate: RTCIceCandidateInit): Promise<void>
  close(): void
  onicecandidate: ((event: { candidate: RTCIceCandidateInit | null }) => void) | null
}

export type WebSocketFactory = (url: string) => WebSocketLike
export type PeerConnectionFactory = (config: RTCConfiguration) => RtcPeerConnectionLike

export interface NomidocloudWebRtcTunnelOptions {
  hubUrl: string
  hubWsUrl?: string
  targetNas: string
  token: string
  fetchImpl?: typeof fetch
  webSocketFactory?: WebSocketFactory
  peerConnectionFactory?: PeerConnectionFactory
  requestTimeoutMs?: number
}

/** Reassembles chunked JSON payloads delivered over a WebRTC DataChannel. */
export class WebRtcChunkAssembler {
  private readonly buffers = new Map<string, { total: number; chunks: Map<number, string> }>()

  get pendingCount(): number {
    return this.buffers.size
  }

  push(frame: WebRtcChunkFrame): string | null {
    if (!frame || frame.type !== 'chunk' || typeof frame.id !== 'string' || !frame.id) {
      throw new Error('Invalid WebRTC chunk frame id or type')
    }
    if (!Number.isInteger(frame.total) || frame.total <= 0 || frame.total > WEBRTC_MAX_CHUNKS) {
      throw new Error(`Invalid WebRTC chunk total: ${frame.total}`)
    }
    if (!Number.isInteger(frame.seq) || frame.seq < 0 || frame.seq >= frame.total) {
      throw new Error(`Out-of-range WebRTC chunk seq: ${frame.seq} of ${frame.total}`)
    }
    if (typeof frame.data !== 'string') throw new Error('WebRTC chunk data must be a string')

    let buffer = this.buffers.get(frame.id)
    if (buffer) {
      if (buffer.total !== frame.total) {
        this.buffers.delete(frame.id)
        throw new Error(`Conflicting chunk total for message ${frame.id}`)
      }
    } else {
      buffer = { total: frame.total, chunks: new Map<number, string>() }
      this.buffers.set(frame.id, buffer)
    }

    buffer.chunks.set(frame.seq, frame.data)
    if (buffer.chunks.size < buffer.total) return null

    const parts: string[] = []
    for (let index = 0; index < buffer.total; index += 1) {
      const part = buffer.chunks.get(index)
      if (part === undefined) return null
      parts.push(part)
    }
    this.buffers.delete(frame.id)
    return parts.join('')
  }

  clear(): void {
    this.buffers.clear()
  }
}

/** Enforces https:// for Hub HTTP endpoints except on loopback hosts where http:// is allowed for local dev. */
export function assertSecureHubUrl(hubUrl: string): URL {
  const parsed = new URL(hubUrl.trim())
  if (parsed.protocol === 'https:') return parsed
  if (parsed.protocol === 'http:' && isLoopbackHost(parsed.hostname)) return parsed
  throw new Error(`Refusing insecure Hub URL: ${parsed.protocol}//${parsed.host}`)
}

/** Enforces wss:// for signaling except on loopback hosts where ws:// is allowed for local dev. */
export function assertSecureWebSocketUrl(wsUrl: string): URL {
  const parsed = new URL(wsUrl.trim())
  if (parsed.protocol === 'wss:') return parsed
  if (parsed.protocol === 'ws:' && isLoopbackHost(parsed.hostname)) return parsed
  throw new Error(`Refusing insecure WebSocket signaling URL: ${parsed.protocol}//${parsed.host}`)
}

function isValidIceUrl(rawUrl: string): boolean {
  return /^(?:stun|turn|turns):\S+$/i.test(rawUrl.trim())
}

function normalizeIceServer(entry: unknown): HubIceServer | null {
  if (!entry || typeof entry !== 'object') return null
  const candidate = entry as Record<string, unknown>
  const rawUrls = candidate.urls
  let urls: string | string[] | null = null
  if (typeof rawUrls === 'string' && isValidIceUrl(rawUrls)) {
    urls = rawUrls.trim()
  } else if (Array.isArray(rawUrls)) {
    const valid = rawUrls.filter((i): i is string => typeof i === 'string' && isValidIceUrl(i)).map((i) => i.trim())
    if (valid.length > 0) urls = valid
  }
  if (!urls) return null

  const username = typeof candidate.username === 'string' ? candidate.username.trim() : ''
  const credential = typeof candidate.credential === 'string' ? candidate.credential.trim() : ''
  const urlList = Array.isArray(urls) ? urls : [urls]
  if (urlList.some((u) => /^turns?:/i.test(u)) && (!username || !credential)) {
    return null
  }

  const server: HubIceServer = { urls }
  if (username) server.username = username
  if (credential) server.credential = credential
  return server
}

/** Returns the default STUN fallback server derived from the Hub hostname. */
export function buildFallbackIceServers(hubUrl: string): HubIceServer[] {
  return [{ urls: [`stun:${new URL(hubUrl.trim()).hostname}:${WEBRTC_DEFAULT_STUN_PORT}`] }]
}

/** Fetches TURN/STUN ICE servers from Hub, falling back to stun:<hub_host>:3478 on invalid payloads. */
export async function fetchHubIceServers(
  hubUrl: string,
  token: string,
  fetchImpl: typeof fetch = globalThis.fetch
): Promise<HubIceServer[]> {
  assertSecureHubUrl(hubUrl)
  const fallback = buildFallbackIceServers(hubUrl)
  const baseUrl = hubUrl.trim().replace(/\/+$/, '')
  if (!fetchImpl) return fallback
  try {
    const res = await fetchImpl(`${baseUrl}/api/signaling/ice-servers`, {
      method: 'GET',
      headers: { Authorization: `Bearer ${token}`, Accept: 'application/json' }
    })
    if (!res.ok) return fallback
    const data = (await res.json()) as Record<string, unknown> | null
    const ttl = data?.ttl_seconds
    const validTtl = typeof ttl === 'number' && Number.isFinite(ttl) && ttl >= WEBRTC_MIN_ICE_TTL_SECONDS && ttl <= WEBRTC_MAX_ICE_TTL_SECONDS
    if (!data || !validTtl || !Array.isArray(data.ice_servers)) return fallback
    const servers = data.ice_servers.map(normalizeIceServer).filter((i): i is HubIceServer => i !== null)
    return servers.length > 0 ? servers : fallback
  } catch {
    return fallback
  }
}

/** Requests a short-lived signaling ticket from the Hub before opening the signaling WebSocket. */
export async function requestSignalingTicket(
  hubUrl: string,
  token: string,
  targetNas: string,
  fetchImpl: typeof fetch = globalThis.fetch
): Promise<string> {
  assertSecureHubUrl(hubUrl)
  if (!fetchImpl) throw new Error('fetch implementation is unavailable')
  const baseUrl = hubUrl.trim().replace(/\/+$/, '')
  const res = await fetchImpl(`${baseUrl}/api/signaling/ticket`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${token}`, Accept: 'application/json', 'Content-Type': 'application/json' },
    body: JSON.stringify({ target_nas: targetNas, product: 'file' })
  })
  if (!res.ok) throw new Error(`Signaling ticket request failed with HTTP ${res.status}`)
  const data = (await res.json()) as Record<string, unknown> | null
  const ticket = data && typeof data.ticket === 'string' ? data.ticket.trim() : ''
  if (!ticket) throw new Error('Hub returned an empty signaling ticket')
  return ticket
}

/** WebRTC tunnel client connecting through Hub signaling with an ordered DataChannel 'api'. */
export class NomidocloudWebRtcTunnelClient {
  private readonly options: NomidocloudWebRtcTunnelOptions
  private readonly assembler = new WebRtcChunkAssembler()
  private readonly pendingRequests = new Map<
    string,
    { resolve: (res: WebRtcResponse) => void; reject: (err: Error) => void; timer: ReturnType<typeof setTimeout> }
  >()
  private ws: WebSocketLike | null = null
  private pc: RtcPeerConnectionLike | null = null
  private channel: RtcDataChannelLike | null = null
  private requestCounter = 0

  constructor(options: NomidocloudWebRtcTunnelOptions) { this.options = options }
  isConnected(): boolean { return this.channel !== null && this.channel.readyState === 'open' }

  async connect(): Promise<void> {
    const hubParsed = assertSecureHubUrl(this.options.hubUrl)
    const defaultWs = `${hubParsed.protocol === 'http:' ? 'ws:' : 'wss:'}//${hubParsed.host}/ws/client`
    const wsUrl = assertSecureWebSocketUrl(this.options.hubWsUrl ?? defaultWs)

    const fetchImpl = this.options.fetchImpl ?? globalThis.fetch
    const [iceServers, ticket] = await Promise.all([
      fetchHubIceServers(this.options.hubUrl, this.options.token, fetchImpl),
      requestSignalingTicket(this.options.hubUrl, this.options.token, this.options.targetNas, fetchImpl)
    ])
    wsUrl.searchParams.set('target', this.options.targetNas)
    wsUrl.searchParams.set('product', 'file')
    wsUrl.searchParams.set('ticket', ticket)

    const wsFactory: WebSocketFactory =
      this.options.webSocketFactory ?? ((url) => new WebSocket(url) as unknown as WebSocketLike)
    const pcFactory: PeerConnectionFactory =
      this.options.peerConnectionFactory ??
      ((config) => new RTCPeerConnection(config) as unknown as RtcPeerConnectionLike)

    const ws = wsFactory(wsUrl.toString())
    const pc = pcFactory({ iceServers })
    const channel = pc.createDataChannel('api', { ordered: true })
    this.ws = ws
    this.pc = pc
    this.channel = channel
    channel.onmessage = (event) => this.handleChannelMessage(event.data)
    channel.onclose = () => this.rejectPendingRequests(new Error('WebRTC DataChannel closed'))
    channel.onerror = () => this.rejectPendingRequests(new Error('WebRTC DataChannel error'))
    await this.negotiateConnection(ws, pc, channel)
  }

  private negotiateConnection(
    ws: WebSocketLike,
    pc: RtcPeerConnectionLike,
    channel: RtcDataChannelLike
  ): Promise<void> {
    return new Promise((resolve, reject) => {
      let settled = false
      const fail = (err: Error) => {
        if (!settled) { settled = true; reject(err) }
      }
      const succeed = () => {
        if (!settled) { settled = true; resolve() }
      }
      if (channel.readyState === 'open') succeed()
      channel.onopen = () => succeed()
      pc.onicecandidate = (event) => {
        if (event.candidate && ws.readyState === 1) {
          ws.send(JSON.stringify({ type: 'candidate', candidate: event.candidate }))
        }
      }
      ws.onmessage = async (event) => {
        try {
          const msg = JSON.parse(String(event.data)) as Record<string, unknown>
          if (msg.type === 'answer' && typeof msg.sdp === 'string') {
            await pc.setRemoteDescription({ type: 'answer', sdp: msg.sdp })
          } else if ((msg.type === 'candidate' || msg.type === 'ice') && msg.candidate) {
            await pc.addIceCandidate(msg.candidate as RTCIceCandidateInit)
          }
        } catch (error) {
          fail(error instanceof Error ? error : new Error('Signaling message handling failed'))
        }
      }
      ws.onerror = () => fail(new Error('Signaling WebSocket error'))
      ws.onclose = () => {
        if (!settled && channel.readyState !== 'open') fail(new Error('Signaling WebSocket closed before open'))
      }
      const startOffer = async () => {
        try {
          const offer = await pc.createOffer()
          await pc.setLocalDescription(offer)
          ws.send(JSON.stringify({ type: 'offer', sdp: offer.sdp }))
        } catch (error) {
          fail(error instanceof Error ? error : new Error('Failed to create WebRTC offer'))
        }
      }
      if (ws.readyState === 1) void startOffer()
      else ws.onopen = () => void startOffer()
    })
  }

  private handleChannelMessage(rawData: unknown): void {
    try {
      const parsed = JSON.parse(String(rawData)) as Record<string, unknown>
      let response: WebRtcResponse
      if (parsed.type === 'chunk') {
        const reassembled = this.assembler.push(parsed as unknown as WebRtcChunkFrame)
        if (reassembled === null) return
        response = JSON.parse(reassembled) as WebRtcResponse
      } else {
        response = parsed as unknown as WebRtcResponse
      }
      const pending = this.pendingRequests.get(response.id)
      if (!pending) return
      clearTimeout(pending.timer)
      this.pendingRequests.delete(response.id)
      pending.resolve(response)
    } catch {
      // Ignore malformed tunnel frames.
    }
  }

  sendRequest(request: Omit<WebRtcRequest, 'id'> & { id?: string }): Promise<WebRtcResponse> {
    if (!this.channel || this.channel.readyState !== 'open') {
      return Promise.reject(new Error('WebRTC tunnel is not connected'))
    }
    this.requestCounter += 1
    const id = request.id ?? `req-${this.requestCounter}`
    const payload: WebRtcRequest = { ...request, id }
    const timeoutMs = this.options.requestTimeoutMs ?? WEBRTC_DEFAULT_REQUEST_TIMEOUT_MS
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pendingRequests.delete(id)
        reject(new Error(`WebRTC tunnel request ${id} timed out`))
      }, timeoutMs)
      this.pendingRequests.set(id, { resolve, reject, timer })
      this.channel!.send(JSON.stringify(payload))
    })
  }

  private rejectPendingRequests(error: Error): void {
    for (const [id, pending] of this.pendingRequests.entries()) {
      clearTimeout(pending.timer)
      pending.reject(error)
      this.pendingRequests.delete(id)
    }
  }

  close(): void {
    this.rejectPendingRequests(new Error('WebRTC tunnel closed'))
    this.assembler.clear()
    this.channel?.close()
    this.pc?.close()
    this.ws?.close()
    this.channel = null
    this.pc = null
    this.ws = null
  }
}
