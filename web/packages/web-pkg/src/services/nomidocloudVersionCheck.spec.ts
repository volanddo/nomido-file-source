/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import type { VersionStorage, WebVersionEnvironment } from './nomidocloudWebVersionCheck'
import {
  WEB_VERSION_HEADER,
  getWebBuildId,
  handleVersionOutdatedResponse,
  initWebVersionCheck,
  resetWebVersionCheckForTests,
  versionUpdateState,
  withWebVersionHeader
} from './nomidocloudVersionCheck'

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

function createFakeEnvironment(): {
  env: WebVersionEnvironment
  reloadMock: ReturnType<typeof vi.fn>
  unregisterMock: ReturnType<typeof vi.fn>
  cacheDeleteMock: ReturnType<typeof vi.fn>
} {
  const reloadMock = vi.fn()
  const unregisterMock = vi.fn().mockResolvedValue(true)
  const cacheDeleteMock = vi.fn().mockResolvedValue(true)

  const env: WebVersionEnvironment = {
    document: {
      visibilityState: 'visible',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn()
    },
    serviceWorker: {
      getRegistrations: vi.fn().mockResolvedValue([{ unregister: unregisterMock }])
    },
    caches: {
      keys: vi.fn().mockResolvedValue(['nomido-cache-v1']),
      delete: cacheDeleteMock
    },
    reload: reloadMock,
    setInterval: vi.fn().mockReturnValue(1),
    clearInterval: vi.fn()
  }

  return { env, reloadMock, unregisterMock, cacheDeleteMock }
}

describe('nomidocloudVersionCheck', () => {
  beforeEach(() => {
    resetWebVersionCheckForTests()
    delete process.env.VITE_WEB_BUILD_ID
  })

  afterEach(() => {
    resetWebVersionCheckForTests()
    delete process.env.VITE_WEB_BUILD_ID
  })

  it('reads VITE_WEB_BUILD_ID cleanly and returns empty string in dev mode', () => {
    expect(getWebBuildId()).toBe('')
    process.env.VITE_WEB_BUILD_ID = '  build-abc123  '
    expect(getWebBuildId()).toBe('build-abc123')
  })

  it('attaches X-Nomido-Web-Version only to File app-origin/same-origin requests and skips /__nomido/* & non-app origins', () => {
    const baseHeaders = { Authorization: 'Bearer tok' }

    // Empty buildId -> omitted
    expect(withWebVersionHeader(baseHeaders, '/remote.php/dav/files/alice')).toEqual(baseHeaders)

    // Valid buildId on relative and app-origin URLs
    const appOriginOpts = { buildId: 'build-42', currentOrigin: 'https://file.nomidocloud.com' }
    expect(withWebVersionHeader(baseHeaders, '/remote.php/dav/files/alice', appOriginOpts)).toEqual(
      {
        Authorization: 'Bearer tok',
        [WEB_VERSION_HEADER]: 'build-42'
      }
    )
    expect(
      withWebVersionHeader(baseHeaders, 'https://file.app.nomidocloud.com/api/v0/me', appOriginOpts)
    ).toEqual({
      Authorization: 'Bearer tok',
      [WEB_VERSION_HEADER]: 'build-42'
    })
    // Input headers object must not be mutated
    expect(baseHeaders).toEqual({ Authorization: 'Bearer tok' })

    // SEC-1: never attach to /__nomido/* internal paths
    expect(withWebVersionHeader(baseHeaders, '/__nomido/session', appOriginOpts)).toEqual(
      baseHeaders
    )
    expect(
      withWebVersionHeader(
        baseHeaders,
        'https://file.nomidocloud.com/__nomido/sw.js',
        appOriginOpts
      )
    ).toEqual(baseHeaders)

    // SEC-1: never attach to non-app or cross-origin endpoints
    expect(
      withWebVersionHeader(baseHeaders, 'https://nomidocloud.com/api/homes', appOriginOpts)
    ).toEqual(baseHeaders)
    expect(
      withWebVersionHeader(baseHeaders, 'https://photo.nomidocloud.com/api/me', appOriginOpts)
    ).toEqual(baseHeaders)
    expect(
      withWebVersionHeader(baseHeaders, 'https://idp.example.com/oauth/token', appOriginOpts)
    ).toEqual(baseHeaders)
    expect(
      withWebVersionHeader(baseHeaders, '/api/homes', {
        buildId: 'build-42',
        currentOrigin: 'https://nomidocloud.com'
      })
    ).toEqual(baseHeaders)
  })

  it('stays a safe no-op when buildId is empty', async () => {
    const fetchVersion = vi.fn()
    initWebVersionCheck({ buildId: '', fetchVersion })
    await handleVersionOutdatedResponse(426, { error: 'CLIENT_OUTDATED', message: 'Update' })

    expect(fetchVersion).not.toHaveBeenCalled()
    expect(versionUpdateState.value.outdated).toBe(false)
  })

  it('clears caches and reloads on build mismatch, then enters persistent mismatch after 2 reloads', async () => {
    const storage = createMemoryStorage()
    const { env, reloadMock, unregisterMock, cacheDeleteMock } = createFakeEnvironment()
    const onOutdated = vi.fn()
    const fetchVersion = vi.fn().mockResolvedValue({
      version: '1.0.0',
      web_build_id: 'server-build-2',
      min_mobile_version: '1.0.0',
      api_level: 1
    })

    // Reload #1
    initWebVersionCheck({
      buildId: 'client-build-1',
      fetchVersion,
      storage,
      environment: env,
      onOutdated
    })
    await vi.waitFor(() => expect(reloadMock).toHaveBeenCalledTimes(1))
    expect(unregisterMock).toHaveBeenCalledTimes(1)
    expect(cacheDeleteMock).toHaveBeenCalledWith('nomido-cache-v1')
    expect(versionUpdateState.value.outdated).toBe(false)

    // Reload #2
    initWebVersionCheck({
      buildId: 'client-build-1',
      fetchVersion,
      storage,
      environment: env,
      onOutdated
    })
    await vi.waitFor(() => expect(reloadMock).toHaveBeenCalledTimes(2))
    expect(versionUpdateState.value.outdated).toBe(false)

    // Attempt #3 -> persistent mismatch instead of reload loop
    initWebVersionCheck({
      buildId: 'client-build-1',
      fetchVersion,
      storage,
      environment: env,
      onOutdated
    })
    await vi.waitFor(() => expect(versionUpdateState.value.outdated).toBe(true))
    expect(reloadMock).toHaveBeenCalledTimes(2)
    expect(versionUpdateState.value.reason).toBe('persistent-mismatch')
    expect(onOutdated).toHaveBeenCalledWith(
      expect.objectContaining({
        serverBuildId: 'server-build-2',
        clientBuildId: 'client-build-1'
      })
    )
  })

  it('handles HTTP 426 CLIENT_OUTDATED and ignores non-426 responses', async () => {
    const storage = createMemoryStorage()
    const { env, reloadMock } = createFakeEnvironment()
    const onOutdated = vi.fn()
    const fetchVersion = vi
      .fn()
      .mockResolvedValueOnce({
        version: '1.0.0',
        web_build_id: 'build-1',
        min_mobile_version: '1.0.0',
        api_level: 1
      })
      .mockRejectedValueOnce(new Error('network down'))

    initWebVersionCheck({
      buildId: 'build-1',
      fetchVersion,
      storage,
      environment: env,
      onOutdated
    })
    await vi.waitFor(() => expect(fetchVersion).toHaveBeenCalledTimes(1))

    // Non-426 or non-CLIENT_OUTDATED must be ignored
    await handleVersionOutdatedResponse(500, { error: 'CLIENT_OUTDATED' })
    await handleVersionOutdatedResponse(426, { error: 'OTHER' })
    expect(fetchVersion).toHaveBeenCalledTimes(1)

    // Valid 426 triggers version check; when /api/version is unreachable it activates reactive update prompt
    await handleVersionOutdatedResponse(426, {
      error: 'CLIENT_OUTDATED',
      message: 'Please reload Nomidocloud File'
    })
    expect(fetchVersion).toHaveBeenCalledTimes(2)
    expect(reloadMock).not.toHaveBeenCalled()
    expect(versionUpdateState.value).toEqual({
      outdated: true,
      message: 'Please reload Nomidocloud File',
      reason: 'client-outdated'
    })
    expect(onOutdated).toHaveBeenCalledTimes(1)
  })
})
