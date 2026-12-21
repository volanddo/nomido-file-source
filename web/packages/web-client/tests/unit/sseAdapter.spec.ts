import { SSEAdapter } from '../../src/sse'

const sseUrl = 'https://file.nomidocloud.com/ocs/v2.php/apps/notifications/api/v1/notifications/sse'

describe('SSEAdapter 501 termination', () => {
  const originalFetch = globalThis.window?.fetch

  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    if (globalThis.window) {
      globalThis.window.fetch = originalFetch
    }
    vi.restoreAllMocks()
  })

  it('aborts and stops reconnecting immediately when SSE endpoint returns HTTP 501', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          error: 'STREAMING_NOT_SUPPORTED',
          message: 'SSE streaming is not supported over tunnel'
        }),
        {
          status: 501,
          headers: { 'Content-Type': 'application/json' }
        }
      )
    )
    globalThis.window.fetch = fetchMock

    const onOpen = vi.fn()
    const onError = vi.fn()
    const warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => undefined)

    const adapter = new SSEAdapter(sseUrl, {
      headers: { Authorization: 'Bearer token-1' }
    })
    adapter.onopen = onOpen
    adapter.onerror = onError

    await vi.advanceTimersByTimeAsync(0)
    await vi.advanceTimersByTimeAsync(60_000)

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(adapter.readyState).toBe(adapter.CLOSED)
    expect(onOpen).not.toHaveBeenCalled()
    expect(onError).not.toHaveBeenCalled()
    expect(warnSpy).not.toHaveBeenCalled()
  })

  it('still schedules reconnect via onerror for transient non-501 stream errors', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response('service unavailable', {
          status: 503,
          headers: { 'Content-Type': 'text/plain' }
        })
      )
      .mockImplementation(
        () =>
          new Promise<Response>(() => {
            // keep second request pending so no further timers are queued
          })
      )
    globalThis.window.fetch = fetchMock

    const onError = vi.fn()
    vi.spyOn(console, 'warn').mockImplementation(() => undefined)

    const adapter = new SSEAdapter(sseUrl, {
      headers: { Authorization: 'Bearer token-1' }
    })
    adapter.onerror = onError

    await vi.advanceTimersByTimeAsync(0)
    expect(onError).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(50_000)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    adapter.close()
  })
})
