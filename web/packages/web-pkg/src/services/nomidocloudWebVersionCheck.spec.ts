/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import {
  MAX_VERSION_RELOADS,
  VERSION_RELOADS_KEY,
  VersionCheckError,
  WebVersionCheck,
  isClientOutdated,
  type VersionStorage,
  type WebVersionCheckOptions,
  type WebVersionEnvironment
} from './nomidocloudWebVersionCheck'

function createMemoryStorage(): VersionStorage {
  const map = new Map<string, string>()
  return {
    getItem: (key) => map.get(key) ?? null,
    setItem: (key, value) => {
      map.set(key, value)
    },
    removeItem: (key) => {
      map.delete(key)
    }
  }
}

function createFakeEnvironment(overrides?: Partial<WebVersionEnvironment>): {
  env: WebVersionEnvironment
  reloadMock: ReturnType<typeof vi.fn>
  unregisterMock: ReturnType<typeof vi.fn>
  cacheDeleteMock: ReturnType<typeof vi.fn>
  setIntervalMock: ReturnType<typeof vi.fn>
  clearIntervalMock: ReturnType<typeof vi.fn>
  triggerVisibility: (state: string) => void
  triggerInterval: () => void
} {
  const reloadMock = vi.fn()
  const unregisterMock = vi.fn().mockResolvedValue(true)
  const cacheDeleteMock = vi.fn().mockResolvedValue(true)
  let intervalCb: (() => void) | undefined
  const setIntervalMock = vi.fn((cb: () => void) => {
    intervalCb = cb
    return 0
  })
  const clearIntervalMock = vi.fn()
  const listeners = new Set<() => void>()

  const doc = {
    visibilityState: 'visible',
    addEventListener: vi.fn((_type: 'visibilitychange', listener: () => void) => {
      listeners.add(listener)
    }),
    removeEventListener: vi.fn((_type: 'visibilitychange', listener: () => void) => {
      listeners.delete(listener)
    })
  }

  const env: WebVersionEnvironment = {
    document: doc,
    serviceWorker: {
      getRegistrations: vi.fn().mockResolvedValue([{ unregister: unregisterMock }])
    },
    caches: {
      keys: vi.fn().mockResolvedValue(['nomido-cache-v1']),
      delete: cacheDeleteMock
    },
    reload: reloadMock,
    setInterval: setIntervalMock,
    clearInterval: clearIntervalMock,
    ...overrides
  }

  return {
    env,
    reloadMock,
    unregisterMock,
    cacheDeleteMock,
    setIntervalMock,
    clearIntervalMock,
    triggerVisibility: (state: string) => {
      doc.visibilityState = state
      for (const listener of listeners) {
        listener()
      }
    },
    triggerInterval: () => {
      intervalCb?.()
    }
  }
}

function validPayload(buildId = 'build-1') {
  return {
    web_build_id: buildId,
    version: '1.2.3',
    min_mobile_version: '1.0.0',
    api_level: 1
  }
}

function createChecker(overrides: Partial<WebVersionCheckOptions> = {}): {
  checker: WebVersionCheck
  storage: VersionStorage
  fetchVersion: ReturnType<typeof vi.fn>
  onPersistentMismatch: ReturnType<typeof vi.fn>
  onError: ReturnType<typeof vi.fn>
  fakeEnv: ReturnType<typeof createFakeEnvironment>
} {
  const storage = overrides.storage ?? createMemoryStorage()
  const fetchVersionFn =
    overrides.fetchVersion ?? vi.fn().mockResolvedValue(validPayload('build-1'))
  const onPersistentMismatchFn = overrides.onPersistentMismatch ?? vi.fn()
  const onErrorFn = overrides.onError ?? vi.fn()
  const fakeEnv = createFakeEnvironment()

  const checker = new WebVersionCheck({
    buildId: 'build-1',
    statusPageUrl: 'https://home.nomidocloud.com/?home=abc',
    storage,
    environment: fakeEnv.env,
    ...overrides,
    fetchVersion: fetchVersionFn,
    onPersistentMismatch: onPersistentMismatchFn,
    onError: onErrorFn
  })

  return {
    checker,
    storage,
    fetchVersion: fetchVersionFn as ReturnType<typeof vi.fn>,
    onPersistentMismatch: onPersistentMismatchFn as ReturnType<typeof vi.fn>,
    onError: onErrorFn as ReturnType<typeof vi.fn>,
    fakeEnv
  }
}

describe('nomidocloudWebVersionCheck', () => {
  it('validates statusPageUrl for https, allowInsecure loopback/RFC1918, and rejects invalid URLs', () => {
    const base = {
      buildId: 'build-1',
      fetchVersion: vi.fn(),
      storage: createMemoryStorage(),
      onPersistentMismatch: vi.fn(),
      environment: createFakeEnvironment().env
    }

    // Valid https URL
    expect(
      () => new WebVersionCheck({ ...base, statusPageUrl: 'https://home.nomidocloud.com/status' })
    ).not.toThrow()

    // Invalid URLs / protocols / non-insecure http
    const invalidCases: Array<{ url: string; allowInsecure?: boolean }> = [
      { url: '' },
      { url: 'not-a-url' },
      { url: 'javascript:alert(1)' },
      { url: 'ftp://home.nomidocloud.com' },
      { url: 'http://localhost:8080/status', allowInsecure: false },
      { url: 'http://127.0.0.1:8080/status' },
      { url: 'http://example.com/status', allowInsecure: true },
      { url: 'http://8.8.8.8/status', allowInsecure: true },
      { url: 'http://172.15.0.1/status', allowInsecure: true },
      { url: 'http://172.32.0.1/status', allowInsecure: true },
      { url: 'http://169.254.1.1/status', allowInsecure: true }
    ]

    for (const testCase of invalidCases) {
      let caught: unknown
      try {
        new WebVersionCheck({
          ...base,
          statusPageUrl: testCase.url,
          allowInsecure: testCase.allowInsecure
        })
      } catch (err) {
        caught = err
      }
      expect(caught).toBeInstanceOf(VersionCheckError)
      expect((caught as VersionCheckError).code).toBe('INVALID_STATUS_URL')
    }

    // Allowed http with allowInsecure on loopback and RFC 1918
    const allowedInsecureUrls = [
      'http://localhost:3000/status',
      'http://127.0.0.1:8080/status',
      'http://127.1.2.3/status',
      'http://[::1]:8080/status',
      'http://10.0.0.5/status',
      'http://172.16.0.1/status',
      'http://172.31.255.254/status',
      'http://192.168.1.42/status'
    ]
    for (const url of allowedInsecureUrls) {
      expect(
        () => new WebVersionCheck({ ...base, statusPageUrl: url, allowInsecure: true })
      ).not.toThrow()
    }
  })

  it('defaults environment to browser globals when omitted', () => {
    expect(
      () =>
        new WebVersionCheck({
          buildId: 'build-1',
          fetchVersion: vi.fn(),
          statusPageUrl: 'https://home.nomidocloud.com/',
          storage: createMemoryStorage(),
          onPersistentMismatch: vi.fn()
        })
    ).not.toThrow()
  })

  it('start() is idempotent, uses valid intervalMs or 600000ms fallback, checks on visible, and stop() cleans up', async () => {
    const { checker, fetchVersion, fakeEnv } = createChecker({ intervalMs: 15_000 })

    checker.start()
    checker.start() // idempotent

    expect(fakeEnv.setIntervalMock).toHaveBeenCalledTimes(1)
    expect(fakeEnv.setIntervalMock).toHaveBeenCalledWith(expect.any(Function), 15_000)
    expect(fakeEnv.env.document.addEventListener).toHaveBeenCalledTimes(1)
    await vi.waitFor(() => expect(fetchVersion).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 0))

    fakeEnv.triggerInterval()
    await vi.waitFor(() => expect(fetchVersion).toHaveBeenCalledTimes(2))
    await new Promise((r) => setTimeout(r, 0))

    fakeEnv.triggerVisibility('hidden')
    expect(fetchVersion).toHaveBeenCalledTimes(2)

    fakeEnv.triggerVisibility('visible')
    await vi.waitFor(() => expect(fetchVersion).toHaveBeenCalledTimes(3))
    await new Promise((r) => setTimeout(r, 0))

    checker.stop()
    expect(fakeEnv.clearIntervalMock).toHaveBeenCalledWith(0)
    expect(fakeEnv.env.document.removeEventListener).toHaveBeenCalledTimes(1)

    // Invalid intervalMs values fall back to 600000 ms
    for (const badInterval of [undefined, 0, -5, Number.NaN, Number.POSITIVE_INFINITY]) {
      const fallback = createChecker({ intervalMs: badInterval })
      fallback.checker.start()
      expect(fallback.fakeEnv.setIntervalMock).toHaveBeenCalledWith(expect.any(Function), 600_000)
      fallback.checker.stop()
    }
  })

  it('never leaves unhandled rejections on timer or visibility checks when fetch fails', async () => {
    const fetchVersion = vi.fn().mockRejectedValue(new Error('secret internal URL error'))
    const { checker, onError, fakeEnv } = createChecker({ fetchVersion })

    checker.start()
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 0))

    fakeEnv.triggerInterval()
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(2))
    await new Promise((r) => setTimeout(r, 0))

    fakeEnv.triggerVisibility('visible')
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(3))
    await new Promise((r) => setTimeout(r, 0))

    checker.stop()
  })

  it('shares one running check between concurrent checkNow() callers', async () => {
    let resolveFetch!: (value: unknown) => void
    const fetchVersion = vi.fn(
      () =>
        new Promise((resolve) => {
          resolveFetch = resolve
        })
    )
    const { checker } = createChecker({ fetchVersion })

    const p1 = checker.checkNow()
    const p2 = checker.checkNow()
    expect(p1).toBe(p2)
    expect(fetchVersion).toHaveBeenCalledTimes(1)

    resolveFetch(validPayload('build-1'))
    const [o1, o2] = await Promise.all([p1, p2])
    expect(o1).toBe('current')
    expect(o2).toBe('current')

    // Subsequent call runs a new check
    const nextFetch = Promise.resolve(validPayload('build-1'))
    fetchVersion.mockReturnValueOnce(nextFetch)
    expect(await checker.checkNow()).toBe('current')
    expect(fetchVersion).toHaveBeenCalledTimes(2)
  })

  it('validates version payload strictly and reports fixed-message VERSION_UNREACHABLE on fetch failure', async () => {
    const invalidPayloads: unknown[] = [
      null,
      [],
      '1.0.0',
      { ...validPayload(), web_build_id: '' },
      { ...validPayload(), web_build_id: 'bad/id' },
      { ...validPayload(), web_build_id: 'a'.repeat(129) },
      { ...validPayload(), version: '1.2' },
      { ...validPayload(), version: '1234567.0.0' },
      { ...validPayload(), min_mobile_version: 'v1.0.0' },
      { ...validPayload(), api_level: -1 },
      { ...validPayload(), api_level: 1.5 },
      { ...validPayload(), api_level: Number.MAX_SAFE_INTEGER + 1 },
      { ...validPayload(), api_level: '1' }
    ]

    for (const bad of invalidPayloads) {
      const { checker, onError } = createChecker({
        fetchVersion: vi.fn().mockResolvedValue(bad)
      })
      expect(await checker.checkNow()).toBe('error')
      expect(onError).toHaveBeenCalledTimes(1)
      const err = onError.mock.calls[0][0] as VersionCheckError
      expect(err).toBeInstanceOf(VersionCheckError)
      expect(err.code).toBe('INVALID_VERSION_RESPONSE')
    }

    const failing1 = createChecker({
      fetchVersion: vi.fn().mockRejectedValue(new Error('ECONNREFUSED https://secret.internal'))
    })
    const failing2 = createChecker({
      fetchVersion: vi.fn().mockRejectedValue('different failure reason')
    })
    expect(await failing1.checker.checkNow()).toBe('error')
    expect(await failing2.checker.checkNow()).toBe('error')
    const err1 = failing1.onError.mock.calls[0][0] as VersionCheckError
    const err2 = failing2.onError.mock.calls[0][0] as VersionCheckError
    expect(err1.code).toBe('VERSION_UNREACHABLE')
    expect(err2.code).toBe('VERSION_UNREACHABLE')
    expect(err1.message).toBe(err2.message)
    expect(err1.message).not.toContain('secret.internal')
  })

  it('removes reload counter and returns current when build matches', async () => {
    const storage = createMemoryStorage()
    storage.setItem(VERSION_RELOADS_KEY, JSON.stringify({ build: 'build-2', count: 1 }))
    const { checker } = createChecker({ storage, buildId: 'build-1' })

    expect(await checker.checkNow()).toBe('current')
    expect(storage.getItem(VERSION_RELOADS_KEY)).toBeNull()
  })

  it('reloads with cache cleanup below MAX_VERSION_RELOADS, resets count for malformed/other-build values, and emits persistent-mismatch at limit', async () => {
    const storage = createMemoryStorage()
    storage.setItem(VERSION_RELOADS_KEY, 'not-valid-json')
    const { checker, onPersistentMismatch, fakeEnv, fetchVersion } = createChecker({
      buildId: 'client-1',
      storage,
      fetchVersion: vi.fn().mockResolvedValue(validPayload('server-2'))
    })

    // Malformed value counts as 0 -> stores 1 and reloads, ignoring SW/cache errors
    fakeEnv.unregisterMock.mockRejectedValueOnce(new Error('sw error'))
    fakeEnv.cacheDeleteMock.mockRejectedValueOnce(new Error('cache error'))
    expect(await checker.checkNow()).toBe('reloading')
    expect(JSON.parse(storage.getItem(VERSION_RELOADS_KEY) ?? '')).toEqual({
      build: 'server-2',
      count: 1
    })
    expect(fakeEnv.unregisterMock).toHaveBeenCalledTimes(1)
    expect(fakeEnv.cacheDeleteMock).toHaveBeenCalledWith('nomido-cache-v1')
    expect(fakeEnv.reloadMock).toHaveBeenCalledTimes(1)

    // Counter from a different build counts as 0
    storage.setItem(VERSION_RELOADS_KEY, JSON.stringify({ build: 'old-server', count: 99 }))
    expect(await checker.checkNow()).toBe('reloading')
    expect(JSON.parse(storage.getItem(VERSION_RELOADS_KEY) ?? '')).toEqual({
      build: 'server-2',
      count: 1
    })

    // Increment to MAX_VERSION_RELOADS (2) -> still reloads once more
    expect(await checker.checkNow()).toBe('reloading')
    expect(JSON.parse(storage.getItem(VERSION_RELOADS_KEY) ?? '')).toEqual({
      build: 'server-2',
      count: MAX_VERSION_RELOADS
    })
    expect(fakeEnv.reloadMock).toHaveBeenCalledTimes(3)

    // At limit -> persistent-mismatch once per server build, no reload
    expect(await checker.checkNow()).toBe('persistent-mismatch')
    expect(await checker.checkNow()).toBe('persistent-mismatch')
    expect(fakeEnv.reloadMock).toHaveBeenCalledTimes(3)
    expect(onPersistentMismatch).toHaveBeenCalledTimes(1)
    expect(onPersistentMismatch).toHaveBeenCalledWith({
      statusPageUrl: 'https://home.nomidocloud.com/?home=abc',
      serverBuildId: 'server-2',
      clientBuildId: 'client-1'
    })

    // A new server build triggers persistent-mismatch again once its limit is hit
    storage.setItem(
      VERSION_RELOADS_KEY,
      JSON.stringify({ build: 'server-3', count: MAX_VERSION_RELOADS })
    )
    fetchVersion.mockResolvedValue(validPayload('server-3'))
    expect(await checker.checkNow()).toBe('persistent-mismatch')
    expect(onPersistentMismatch).toHaveBeenCalledTimes(2)
  })

  it('triggers persistent-mismatch without reload when storage cannot be read or written', async () => {
    const unreadableStorage: VersionStorage = {
      getItem: () => {
        throw new Error('SecurityError')
      },
      setItem: vi.fn(),
      removeItem: vi.fn()
    }
    const readFail = createChecker({
      buildId: 'client-1',
      storage: unreadableStorage,
      fetchVersion: vi.fn().mockResolvedValue(validPayload('server-2'))
    })
    expect(await readFail.checker.checkNow()).toBe('persistent-mismatch')
    expect(readFail.fakeEnv.reloadMock).not.toHaveBeenCalled()
    expect(readFail.onPersistentMismatch).toHaveBeenCalledTimes(1)

    const unwritableStorage: VersionStorage = {
      getItem: () => null,
      setItem: () => {
        throw new Error('QuotaExceededError')
      },
      removeItem: vi.fn()
    }
    const writeFail = createChecker({
      buildId: 'client-1',
      storage: unwritableStorage,
      fetchVersion: vi.fn().mockResolvedValue(validPayload('server-2'))
    })
    expect(await writeFail.checker.checkNow()).toBe('persistent-mismatch')
    expect(writeFail.fakeEnv.reloadMock).not.toHaveBeenCalled()
    expect(writeFail.onPersistentMismatch).toHaveBeenCalledTimes(1)
  })

  it('routes host callback exceptions to onError and never breaks the check', async () => {
    const callbackError = new Error('UI callback boom')
    const storage = createMemoryStorage()
    storage.setItem(
      VERSION_RELOADS_KEY,
      JSON.stringify({ build: 'server-2', count: MAX_VERSION_RELOADS })
    )
    const { checker, onError } = createChecker({
      buildId: 'client-1',
      storage,
      fetchVersion: vi.fn().mockResolvedValue(validPayload('server-2')),
      onPersistentMismatch: () => {
        throw callbackError
      }
    })

    expect(await checker.checkNow()).toBe('persistent-mismatch')
    expect(onError).toHaveBeenCalledWith(callbackError)

    // Throwing onError itself also never breaks the check
    const throwingErrorChecker = createChecker({
      fetchVersion: vi.fn().mockRejectedValue(new Error('down')),
      onError: () => {
        throw new Error('onError failed')
      }
    })
    expect(await throwingErrorChecker.checker.checkNow()).toBe('error')
  })

  it('evaluates isClientOutdated and delegates handleResponse only on 426 CLIENT_OUTDATED', async () => {
    expect(isClientOutdated(426, { error: 'CLIENT_OUTDATED' })).toBe(true)
    expect(isClientOutdated(426, { error: 'CLIENT_OUTDATED', message: 'reload' })).toBe(true)
    expect(isClientOutdated(200, { error: 'CLIENT_OUTDATED' })).toBe(false)
    expect(isClientOutdated(426, { error: 'OTHER' })).toBe(false)
    expect(isClientOutdated(426, null)).toBe(false)
    expect(isClientOutdated(426, ['CLIENT_OUTDATED'])).toBe(false)
    expect(isClientOutdated(426, 'CLIENT_OUTDATED')).toBe(false)

    const { checker, fetchVersion } = createChecker({
      buildId: 'build-1',
      fetchVersion: vi.fn().mockResolvedValue(validPayload('build-1'))
    })

    expect(await checker.handleResponse(500, { error: 'CLIENT_OUTDATED' })).toBeNull()
    expect(await checker.handleResponse(426, { error: 'OTHER' })).toBeNull()
    expect(fetchVersion).not.toHaveBeenCalled()

    expect(await checker.handleResponse(426, { error: 'CLIENT_OUTDATED' })).toBe('current')
    expect(fetchVersion).toHaveBeenCalledTimes(1)
  })
})
