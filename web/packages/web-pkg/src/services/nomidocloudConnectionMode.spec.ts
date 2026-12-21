/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import {
  DEFAULT_FILE_PORT,
  NomidocloudPlaintextConsentStore,
  PlaintextTransportError,
  buildLanDiscoveryCandidates,
  isLoopbackHost,
  isPlaintextNonLoopbackHttpUrl,
  probeLanHealth,
  type StorageLike
} from './nomidocloudLanDiscovery'
import {
  NomidocloudWebRtcTunnelClient,
  WEBRTC_MAX_CHUNKS,
  WebRtcChunkAssembler,
  assertSecureHubUrl,
  assertSecureWebSocketUrl,
  fetchHubIceServers,
  requestSignalingTicket,
  type PeerConnectionFactory,
  type RtcDataChannelLike,
  type RtcPeerConnectionLike,
  type WebSocketFactory,
  type WebSocketLike
} from './nomidocloudWebRtcTunnel'
import { LOCAL_ONLY_MODE_STORAGE_KEY, NomidocloudConnectionModeClient } from './nomidocloudConnectionMode'

function createMemoryStorage(): StorageLike {
  const data = new Map<string, string>()
  return {
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => data.set(key, value),
    removeItem: (key) => { data.delete(key) }
  }
}

function createJsonResponse(status: number, payload: unknown): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: new Headers({ 'content-type': 'application/json' }),
    json: async () => payload,
    text: async () => JSON.stringify(payload)
  } as unknown as Response
}

function createFakeTunnelHarness() {
  const sentChannelMessages: string[] = []
  const sentWsMessages: string[] = []
  const addedIceCandidates: RTCIceCandidateInit[] = []
  let capturedWsUrl = ''
  let channelState = 'connecting'
  let wsState = 1
  let peerConnection: { onicecandidate: ((event: { candidate: RTCIceCandidateInit | null }) => void) | null } | null =
    null

  const channel: RtcDataChannelLike = {
    label: 'api',
    get readyState() { return channelState },
    send: (data: string) => sentChannelMessages.push(data),
    close: () => { channelState = 'closed' },
    onopen: null,
    onmessage: null,
    onerror: null,
    onclose: null
  }

  const ws: WebSocketLike = {
    get readyState() { return wsState },
    send: (data: string) => {
      sentWsMessages.push(data)
      if ((JSON.parse(data) as { type?: string }).type === 'offer') {
        queueMicrotask(() => ws.onmessage?.({ data: JSON.stringify({ type: 'answer', sdp: 'v=0\r\n' }) }))
      }
    },
    close: () => { wsState = 3 },
    onopen: null,
    onmessage: null,
    onerror: null,
    onclose: null
  }

  const webSocketFactory: WebSocketFactory = (url) => { capturedWsUrl = url; return ws }
  const peerConnectionFactory: PeerConnectionFactory = () => {
    const pc: RtcPeerConnectionLike = {
      createDataChannel: (label, options) => {
        expect(label).toBe('api')
        expect(options?.ordered).toBe(true)
        return channel
      },
      createOffer: async () => ({ type: 'offer', sdp: 'v=0\r\noffer' }),
      setLocalDescription: async () => undefined,
      setRemoteDescription: async () => { channelState = 'open'; channel.onopen?.({}) },
      addIceCandidate: async (candidate) => {
        addedIceCandidates.push(candidate)
      },
      close: () => undefined,
      onicecandidate: null
    }
    peerConnection = pc
    return pc
  }

  return {
    ws,
    channel,
    webSocketFactory,
    peerConnectionFactory,
    sentChannelMessages,
    sentWsMessages,
    addedIceCandidates,
    emitLocalIceCandidate: (candidate: RTCIceCandidateInit) => peerConnection?.onicecandidate?.({ candidate }),
    getCapturedWsUrl: () => capturedWsUrl
  }
}

describe('nomidocloudLanDiscovery', () => {
  it('identifies loopback hosts and plaintext non-loopback HTTP URLs accurately', () => {
    expect(isLoopbackHost('localhost')).toBe(true)
    expect(isLoopbackHost('127.0.0.1')).toBe(true)
    expect(isLoopbackHost('[::1]')).toBe(true)
    expect(isLoopbackHost('192.168.1.50')).toBe(false)

    expect(isPlaintextNonLoopbackHttpUrl('http://192.168.1.50:8090')).toBe(true)
    expect(isPlaintextNonLoopbackHttpUrl('http://nomido.local:8090')).toBe(true)
    expect(isPlaintextNonLoopbackHttpUrl('https://192.168.1.50:8090')).toBe(false)
    expect(isPlaintextNonLoopbackHttpUrl('http://localhost:8090')).toBe(false)
    expect(isPlaintextNonLoopbackHttpUrl('http://127.0.0.1:8090')).toBe(false)
    expect(isPlaintextNonLoopbackHttpUrl('http://[::1]:8090')).toBe(false)
  })

  it('builds deduplicated LAN discovery candidates with https:// before http:// on port 8090', () => {
    const candidates = buildLanDiscoveryCandidates('http://192.168.1.40:8090/', [
      '192.168.1.40',
      'files.lan'
    ])
    expect(DEFAULT_FILE_PORT).toBe(8090)
    expect(new Set(candidates).size).toBe(candidates.length)
    const firstHttpIndex = candidates.findIndex((c) => c.startsWith('http://'))
    const lastHttpsIndex = candidates.reduce((acc, c, idx) => (c.startsWith('https://') ? idx : acc), -1)
    expect(firstHttpIndex).toBeGreaterThan(lastHttpsIndex)
    expect(candidates).toContain('https://localhost:8090')
    expect(candidates).toContain('https://127.0.0.1:8090')
    expect(candidates).toContain('https://nomido.local:8090')
    expect(candidates).toContain('https://synology.local:8090')
    expect(candidates).toContain('http://192.168.1.40:8090')
    expect(candidates).toContain('https://files.lan:8090')
  })

  it('validates /health JSON strictly (HTTP 200, status === ok, object features)', async () => {
    const okFetch = vi.fn().mockResolvedValue(createJsonResponse(200, { status: 'ok', features: { webrtc: true } }))
    expect(await probeLanHealth('https://nomido.local:8090', { fetchImpl: okFetch })).toEqual({
      ok: true,
      url: 'https://nomido.local:8090',
      features: { webrtc: true },
      payload: { status: 'ok', features: { webrtc: true } }
    })
    const badFeaturesFetch = vi.fn().mockResolvedValue(createJsonResponse(200, { status: 'ok', features: ['bad'] }))
    expect((await probeLanHealth('https://nomido.local:8090', { fetchImpl: badFeaturesFetch })).ok).toBe(false)
    const non200Fetch = vi.fn().mockResolvedValue(createJsonResponse(503, { status: 'ok', features: {} }))
    expect((await probeLanHealth('https://nomido.local:8090', { fetchImpl: non200Fetch })).ok).toBe(false)
  })
})

describe('nomidocloudWebRtcTunnel', () => {
  it('reassembles out-of-order chunks and rejects invalid frames', () => {
    const assembler = new WebRtcChunkAssembler()
    expect(assembler.push({ type: 'chunk', id: 'm1', seq: 1, total: 2, data: 'world' })).toBeNull()
    expect(assembler.push({ type: 'chunk', id: 'm1', seq: 0, total: 2, data: 'hello ' })).toBe('hello world')
    expect(assembler.pendingCount).toBe(0)

    expect(() => assembler.push({ type: 'chunk', id: 'bad1', seq: 0, total: 0, data: 'x' })).toThrow()
    expect(() =>
      assembler.push({ type: 'chunk', id: 'bad2', seq: 0, total: WEBRTC_MAX_CHUNKS + 1, data: 'x' })
    ).toThrow()
    expect(() => assembler.push({ type: 'chunk', id: 'bad3', seq: 2, total: 2, data: 'x' })).toThrow()
    assembler.push({ type: 'chunk', id: 'conflict', seq: 0, total: 3, data: 'a' })
    expect(() => assembler.push({ type: 'chunk', id: 'conflict', seq: 1, total: 4, data: 'b' })).toThrow()
  })

  it('rejects non-loopback ws:// signaling URLs while permitting wss:// and loopback ws://', () => {
    expect(assertSecureWebSocketUrl('wss://hub.nomidocloud.com/ws/client').protocol).toBe('wss:')
    expect(assertSecureWebSocketUrl('ws://localhost:8080/ws/client').hostname).toBe('localhost')
    expect(assertSecureWebSocketUrl('ws://127.0.0.1:8080/ws/client').hostname).toBe('127.0.0.1')
    expect(() => assertSecureWebSocketUrl('ws://hub.nomidocloud.com/ws/client')).toThrow()
  })

  it('enforces https:// or loopback http:// for Hub URLs before any network call', async () => {
    expect(assertSecureHubUrl('https://hub.nomidocloud.com').protocol).toBe('https:')
    expect(assertSecureHubUrl('http://localhost:8080').hostname).toBe('localhost')
    expect(assertSecureHubUrl('http://127.0.0.1:8080').hostname).toBe('127.0.0.1')
    expect(() => assertSecureHubUrl('http://hub.nomidocloud.com')).toThrow()
    expect(() => assertSecureHubUrl('not-a-url')).toThrow()

    const fetchMock = vi.fn() as unknown as typeof fetch
    const wsFactory = vi.fn()
    await expect(fetchHubIceServers('http://hub.nomidocloud.com', 'tok', fetchMock)).rejects.toThrow()
    await expect(requestSignalingTicket('http://hub.nomidocloud.com', 'tok', 'nas-1', fetchMock)).rejects.toThrow()
    const badHubTunnel = new NomidocloudWebRtcTunnelClient({
      hubUrl: 'http://hub.nomidocloud.com', targetNas: 'nas-1', token: 'tok', fetchImpl: fetchMock, webSocketFactory: wsFactory
    })
    await expect(badHubTunnel.connect()).rejects.toThrow()
    const badWsTunnel = new NomidocloudWebRtcTunnelClient({
      hubUrl: 'https://hub.nomidocloud.com', hubWsUrl: 'ws://hub.nomidocloud.com/ws/client',
      targetNas: 'nas-1', token: 'tok', fetchImpl: fetchMock, webSocketFactory: wsFactory
    })
    await expect(badWsTunnel.connect()).rejects.toThrow()
    expect(fetchMock).not.toHaveBeenCalled()
    expect(wsFactory).not.toHaveBeenCalled()
  })

  it('fetches ICE servers with TTL bounds and falls back to stun:<hub_host>:3478', async () => {
    const validFetch = vi.fn().mockResolvedValue(
      createJsonResponse(200, {
        ttl_seconds: 3600,
        ice_servers: [{ urls: ['turns:turn.nomidocloud.com:5349'], username: 'u', credential: 'p' }]
      })
    )
    expect(await fetchHubIceServers('https://hub.nomidocloud.com', 'tok', validFetch)).toEqual([
      { urls: ['turns:turn.nomidocloud.com:5349'], username: 'u', credential: 'p' }
    ])

    const badTtlFetch = vi.fn().mockResolvedValue(
      createJsonResponse(200, { ttl_seconds: 60, ice_servers: [{ urls: 'stun:other.example:3478' }] })
    )
    expect(await fetchHubIceServers('https://hub.nomidocloud.com', 'tok', badTtlFetch)).toEqual([
      { urls: ['stun:hub.nomidocloud.com:3478'] }
    ])

    const failingFetch = vi.fn().mockRejectedValue(new Error('offline'))
    expect(await fetchHubIceServers('https://hub.nomidocloud.com', 'tok', failingFetch)).toEqual([
      { urls: ['stun:hub.nomidocloud.com:3478'] }
    ])

    const invalidIceFetch = vi.fn().mockResolvedValue(
      createJsonResponse(200, {
        ttl_seconds: 600,
        ice_servers: [
          { urls: 'stun:' },
          { urls: 'turn:bad host', username: 'u', credential: 'p' },
          { urls: 'turn:turn.nomidocloud.com:3478' },
          { urls: 'turns:turn.nomidocloud.com:5349', username: '   ', credential: 'p' },
          { urls: 'turns:turn.nomidocloud.com:5349', username: 'u', credential: '' }
        ]
      })
    )
    expect(await fetchHubIceServers('https://hub.nomidocloud.com', 'tok', invalidIceFetch)).toEqual([
      { urls: ['stun:hub.nomidocloud.com:3478'] }
    ])
  })

  it('handles chunked WebRtcResponse, signaling ticket payload, and ICE candidate exchange', async () => {
    const harness = createFakeTunnelHarness()
    let ticketInit: RequestInit | undefined
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/signaling/ice-servers')) {
        return createJsonResponse(200, { ttl_seconds: 600, ice_servers: [{ urls: ['stun:hub.nomidocloud.com:3478'] }] })
      }
      if (url.endsWith('/api/signaling/ticket')) {
        ticketInit = init
        return createJsonResponse(200, { ticket: 'ticket-abc' })
      }
      return createJsonResponse(404, {})
    }) as unknown as typeof fetch

    const tunnel = new NomidocloudWebRtcTunnelClient({
      hubUrl: 'https://hub.nomidocloud.com',
      targetNas: 'nas-1',
      token: 'jwt-1',
      fetchImpl: fetchMock,
      webSocketFactory: harness.webSocketFactory,
      peerConnectionFactory: harness.peerConnectionFactory
    })

    await tunnel.connect()
    expect(ticketInit?.method).toBe('POST')
    expect((ticketInit?.headers as Record<string, string>)?.['Content-Type']).toBe('application/json')
    expect(JSON.parse(String(ticketInit?.body))).toEqual({ target_nas: 'nas-1', product: 'file' })
    expect(harness.getCapturedWsUrl()).toBe(
      'wss://hub.nomidocloud.com/ws/client?target=nas-1&product=file&ticket=ticket-abc'
    )

    const localCandidate: RTCIceCandidateInit = { candidate: 'candidate:1 1 UDP 2122252543 192.168.1.5 5000 typ host' }
    const remoteCandidate: RTCIceCandidateInit = { candidate: 'candidate:2 1 UDP 2122252543 192.168.1.10 5001 typ host' }
    const legacyCandidate: RTCIceCandidateInit = { candidate: 'candidate:3 1 UDP 2122252543 192.168.1.11 5002 typ host' }
    harness.emitLocalIceCandidate(localCandidate)
    expect(harness.sentWsMessages.map((m) => JSON.parse(m))).toContainEqual({
      type: 'candidate',
      candidate: localCandidate
    })
    await harness.ws.onmessage?.({ data: JSON.stringify({ type: 'candidate', candidate: remoteCandidate }) })
    await harness.ws.onmessage?.({ data: JSON.stringify({ type: 'ice', candidate: legacyCandidate }) })
    expect(harness.addedIceCandidates).toEqual([remoteCandidate, legacyCandidate])

    const responsePromise = tunnel.sendRequest({ id: 'req-42', method: 'GET', path: '/health' })
    const fullPayload = JSON.stringify({ id: 'req-42', status: 200, body: 'chunked-ok' })
    const mid = Math.floor(fullPayload.length / 2)
    harness.channel.onmessage?.({
      data: JSON.stringify({ type: 'chunk', id: 'resp-42', seq: 0, total: 2, data: fullPayload.slice(0, mid) })
    })
    harness.channel.onmessage?.({
      data: JSON.stringify({ type: 'chunk', id: 'resp-42', seq: 1, total: 2, data: fullPayload.slice(mid) })
    })
    await expect(responsePromise).resolves.toEqual({ id: 'req-42', status: 200, body: 'chunked-ok' })
  })
})

describe('NomidocloudConnectionModeClient (Acceptance Test #1)', () => {
  it('1) resolves local when LAN /health probe succeeds and skips Hub', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === 'https://192.168.1.20:8090/health') {
        return createJsonResponse(200, { status: 'ok', features: { files: true } })
      }
      if (url === 'https://192.168.1.20:8090/api/v1/files') {
        return createJsonResponse(200, { items: ['a.txt'] })
      }
      throw new Error(`Unexpected URL: ${url}`)
    }) as unknown as typeof fetch
    const wsFactory = vi.fn()

    const client = new NomidocloudConnectionModeClient({
      localUrl: 'https://192.168.1.20:8090',
      hubUrl: 'https://hub.nomidocloud.com',
      targetNas: 'nas-1',
      token: 'tok',
      storage: createMemoryStorage(),
      fetchImpl: fetchMock,
      webSocketFactory: wsFactory
    })

    expect(await client.initialize()).toBe('local')
    expect(wsFactory).not.toHaveBeenCalled()
    const res = await client.request({ method: 'GET', path: '/api/v1/files' })
    expect(res.status).toBe(200)
    expect(JSON.parse(res.body ?? '{}')).toEqual({ items: ['a.txt'] })
  })

  it('2) falls back to Hub WebRTC tunnel when LAN probe fails', async () => {
    const harness = createFakeTunnelHarness()
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/health')) throw new Error('LAN unreachable')
      if (url.endsWith('/api/signaling/ice-servers')) {
        return createJsonResponse(200, { ttl_seconds: 600, ice_servers: [{ urls: ['stun:hub.nomidocloud.com:3478'] }] })
      }
      return createJsonResponse(200, { ticket: 'hub-ticket-1' })
    }) as unknown as typeof fetch

    const client = new NomidocloudConnectionModeClient({
      localUrl: 'https://192.168.1.20:8090',
      hubUrl: 'https://hub.nomidocloud.com',
      targetNas: 'nas-1',
      token: 'tok',
      storage: createMemoryStorage(),
      fetchImpl: fetchMock,
      webSocketFactory: harness.webSocketFactory,
      peerConnectionFactory: harness.peerConnectionFactory
    })

    expect(await client.initialize()).toBe('webrtc')
    const reqPromise = client.request({ method: 'GET', path: '/api/v1/ping' })
    const sent = JSON.parse(harness.sentChannelMessages[0]) as { id: string }
    harness.channel.onmessage?.({ data: JSON.stringify({ id: sent.id, status: 200, body: 'pong' }) })
    expect(await reqPromise).toEqual({ status: 200, headers: undefined, body: 'pong' })
  })

  it('3) LOCAL_ONLY_MODE resolves local immediately without EVER contacting Hub', async () => {
    const storage = createMemoryStorage()
    storage.setItem(LOCAL_ONLY_MODE_STORAGE_KEY, 'true')
    const fetchMock = vi.fn() as unknown as typeof fetch
    const wsFactory = vi.fn()

    const client = new NomidocloudConnectionModeClient({
      localUrl: 'http://localhost:8090',
      hubUrl: 'https://hub.nomidocloud.com',
      targetNas: 'nas-1',
      token: 'tok',
      storage,
      fetchImpl: fetchMock,
      webSocketFactory: wsFactory
    })

    expect(client.isLocalOnlyMode()).toBe(true)
    expect(await client.initialize()).toBe('local')
    expect(fetchMock).not.toHaveBeenCalled()
    expect(wsFactory).not.toHaveBeenCalled()
    client.setLocalOnlyMode(false)
    expect(storage.getItem(LOCAL_ONLY_MODE_STORAGE_KEY)).toBe('false')
  })

  it('4) requires explicit user consent before sending requests over plaintext non-loopback HTTP', async () => {
    const storage = createMemoryStorage()
    const consentStore = new NomidocloudPlaintextConsentStore(storage)
    const fetchMock = vi.fn(async () => createJsonResponse(200, { ok: true })) as unknown as typeof fetch

    const client = new NomidocloudConnectionModeClient({
      localUrl: 'http://192.168.1.50:8090',
      localOnlyMode: true,
      storage,
      consentStore,
      fetchImpl: fetchMock
    })

    await client.initialize()
    await expect(client.request({ method: 'GET', path: '/api/v1/files' })).rejects.toBeInstanceOf(
      PlaintextTransportError
    )
    expect(fetchMock).not.toHaveBeenCalled()

    consentStore.grantConsent('http://192.168.1.50:8090')
    const res = await client.request({ method: 'GET', path: '/api/v1/files' })
    expect(res.status).toBe(200)
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('5) propagates base64_body, base64_data, and error on WebRTC tunnel requests', async () => {
    const harness = createFakeTunnelHarness()
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/health')) throw new Error('LAN unreachable')
      if (url.endsWith('/api/signaling/ice-servers')) {
        return createJsonResponse(200, { ttl_seconds: 600, ice_servers: [{ urls: ['stun:hub.nomidocloud.com:3478'] }] })
      }
      return createJsonResponse(200, { ticket: 'hub-ticket-bin' })
    }) as unknown as typeof fetch

    const client = new NomidocloudConnectionModeClient({
      localUrl: 'https://192.168.1.20:8090',
      hubUrl: 'https://hub.nomidocloud.com',
      targetNas: 'nas-1',
      token: 'tok',
      storage: createMemoryStorage(),
      fetchImpl: fetchMock,
      webSocketFactory: harness.webSocketFactory,
      peerConnectionFactory: harness.peerConnectionFactory
    })

    expect(await client.initialize()).toBe('webrtc')
    const binPromise = client.request({ method: 'PUT', path: '/dav/file.bin', base64_body: 'AQID' })
    const sentBin = JSON.parse(harness.sentChannelMessages[0]) as { id: string; base64_body?: string }
    expect(sentBin.base64_body).toBe('AQID')
    harness.channel.onmessage?.({
      data: JSON.stringify({ id: sentBin.id, status: 200, headers: { 'content-type': 'application/octet-stream' }, base64_data: 'BAUG' })
    })
    expect(await binPromise).toEqual({
      status: 200,
      headers: { 'content-type': 'application/octet-stream' },
      body: null,
      base64_data: 'BAUG'
    })

    const errPromise = client.request({ method: 'GET', path: '/dav/missing.bin' })
    const sentErr = JSON.parse(harness.sentChannelMessages[1]) as { id: string }
    harness.channel.onmessage?.({
      data: JSON.stringify({ id: sentErr.id, status: 502, error: 'upstream error' })
    })
    expect(await errPromise).toEqual({ status: 502, headers: undefined, body: null, error: 'upstream error' })
  })

  it('6) probes default LAN discovery candidates when localUrl is omitted', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === 'https://nomido.local:8090/health') {
        return createJsonResponse(200, { status: 'ok', features: { files: true } })
      }
      return createJsonResponse(503, {})
    }) as unknown as typeof fetch
    const wsFactory = vi.fn()

    const client = new NomidocloudConnectionModeClient({
      hubUrl: 'https://hub.nomidocloud.com',
      targetNas: 'nas-1',
      token: 'tok',
      storage: createMemoryStorage(),
      fetchImpl: fetchMock,
      webSocketFactory: wsFactory
    })

    expect(await client.initialize()).toBe('local')
    expect(client.getActiveLocalUrl()).toBe('https://nomido.local:8090')
    expect(wsFactory).not.toHaveBeenCalled()
  })

  it('7) decodes base64_body to Uint8Array in local mode when req.body is absent', async () => {
    const fetchMock = vi.fn(async () => createJsonResponse(200, { ok: true })) as unknown as typeof fetch
    const client = new NomidocloudConnectionModeClient({
      localUrl: 'https://192.168.1.20:8090',
      localOnlyMode: true,
      storage: createMemoryStorage(),
      fetchImpl: fetchMock
    })
    await client.initialize()
    await client.request({ method: 'PUT', path: '/dav/bin', base64_body: 'AQID' })
    const [, init] = (fetchMock as unknown as ReturnType<typeof vi.fn>).mock.calls[0] as [string, RequestInit]
    expect(init.body).toBeInstanceOf(Uint8Array)
    expect(Array.from(init.body as Uint8Array)).toEqual([1, 2, 3])
  })
})
