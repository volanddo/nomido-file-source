/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import App from '../../../src/App.vue'
import NomidocloudAppOriginError from '../../../src/components/NomidocloudAppOriginError.vue'
import { useLayout } from '../../../src/composables/layout'
import {
  appOriginBootstrapState,
  bootstrapAppOriginSession,
  resetAppOriginBootstrapForTests
} from '../../../src/container/nomidocloudAppOriginBootstrap'
import { authService } from '../../../src/services/auth'
import {
  WebThemeType,
  initWebVersionCheck,
  resetWebVersionCheckForTests,
  useAuthStore,
  useNomidocloudEntitlementStore
} from '@opencloud-eu/web-pkg'
import {
  RouteLocation,
  createTestingPinia,
  defaultComponentMocks,
  defaultPlugins,
  shallowMount
} from '@opencloud-eu/web-test-helpers'
import { mock } from 'vitest-mock-extended'
import { computed, nextTick } from 'vue'
import { Router, routeLocationKey } from 'vue-router'
import { createGettext } from 'vue3-gettext'

vi.mock('../../../src/composables/layout')
vi.mock('../../../src/services/auth', () => ({
  authService: {
    initialize: vi.fn(),
    loginUser: vi.fn()
  }
}))
vi.mock('@opencloud-eu/web-pkg', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@opencloud-eu/web-pkg')>()),
  initWebVersionCheck: vi.fn()
}))

function createJsonResponse(status: number, body: unknown): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: new Headers({ 'content-type': 'application/json' }),
    json: async () => body
  } as unknown as Response
}

describe('nomidocloud app-origin bootstrap', () => {
  beforeEach(() => {
    createTestingPinia({ stubActions: false })
    resetAppOriginBootstrapForTests()
    resetWebVersionCheckForTests()
    vi.mocked(authService.loginUser).mockReset()
    vi.mocked(initWebVersionCheck).mockReset()
  })

  afterEach(() => {
    resetAppOriginBootstrapForTests()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('stays inactive on non-app-origin hosts without probing /__nomido/session', async () => {
    const fetchMock = vi.fn()
    const authStore = useAuthStore()

    const status = await bootstrapAppOriginSession({
      authStore,
      hostname: 'localhost',
      fetchImpl: fetchMock as unknown as typeof fetch
    })

    expect(status).toBe('inactive')
    expect(appOriginBootstrapState.value.status).toBe('inactive')
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('exchanges /__nomido/session token at same-origin hub-sso, keeps the token out of browser storage, and skips OIDC redirect', async () => {
    const probeFetch = vi.fn().mockResolvedValue(
      createJsonResponse(200, {
        home_id: 'home-42',
        product_id: 'file',
        token: 'hub-sso-jwt',
        expires_in: 300
      })
    )
    const exchangeFetch = vi.fn().mockResolvedValue(
      createJsonResponse(200, {
        access_token: 'nas-access-token',
        entitlement: { status: 'pro', ent_pro: true, write_allowed: true }
      })
    )
    vi.stubGlobal('fetch', exchangeFetch)

    const authStore = useAuthStore()
    const entitlementStore = useNomidocloudEntitlementStore()
    const routerReplace = vi.fn().mockResolvedValue(undefined)
    const router = {
      currentRoute: { value: { path: '/login', query: { redirectUrl: '/files/spaces/personal' } } },
      replace: routerReplace
    } as unknown as Router

    const status = await bootstrapAppOriginSession({
      authStore,
      entitlementStore,
      router,
      hostname: 'file.nomidocloud.com',
      origin: 'https://file.nomidocloud.com',
      fetchImpl: probeFetch as unknown as typeof fetch
    })

    expect(status).toBe('authenticated')
    expect(probeFetch).toHaveBeenCalledWith('/__nomido/session', {
      method: 'GET',
      credentials: 'include',
      cache: 'no-store',
      headers: { Accept: 'application/json' }
    })
    expect(exchangeFetch).toHaveBeenCalledWith(
      'https://file.nomidocloud.com/api/auth/hub-sso',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ token: 'hub-sso-jwt' })
      })
    )
    for (const storage of [window.sessionStorage, window.localStorage]) {
      for (let i = 0; i < storage.length; i++) {
        expect(storage.getItem(storage.key(i) as string)).not.toBe('nas-access-token')
      }
    }
    expect(authStore.accessToken).toBe('nas-access-token')
    expect(authStore.userContextReady).toBe(true)
    expect(entitlementStore.status).toBe('pro')
    expect(routerReplace).toHaveBeenCalledWith('/files/spaces/personal')
    expect(authService.loginUser).not.toHaveBeenCalled()
  })

  it('fails closed on 401 NOT_SIGNED_IN without clearing into OIDC redirect', async () => {
    const probeFetch = vi.fn().mockResolvedValue(
      createJsonResponse(401, {
        error: 'NOT_SIGNED_IN',
        home_id: 'home-42',
        message: 'Sign in to Nomidocloud to continue'
      })
    )
    const authStore = useAuthStore()
    authStore.setAccessToken('stale-token')
    authStore.setUserContextReady(true)

    const status = await bootstrapAppOriginSession({
      authStore,
      hostname: 'file.app.nomidocloud.com',
      fetchImpl: probeFetch as unknown as typeof fetch
    })

    expect(status).toBe('unauthenticated')
    expect(appOriginBootstrapState.value).toEqual({
      status: 'unauthenticated',
      homeId: 'home-42',
      message: 'Sign in to Nomidocloud to continue'
    })
    expect(authStore.accessToken).toBeNull()
    expect(authStore.userContextReady).toBeNull()
    expect(authService.loginUser).not.toHaveBeenCalled()
  })

  it('fails closed on hub-sso exchange failure', async () => {
    const probeFetch = vi.fn().mockResolvedValue(
      createJsonResponse(200, {
        home_id: 'home-99',
        product_id: 'file',
        token: 'hub-sso-jwt',
        expires_in: 300
      })
    )
    const exchangeFetch = vi.fn().mockResolvedValue(
      createJsonResponse(401, {
        error: 'INVALID_SSO_TOKEN',
        message: 'SSO token expired'
      })
    )
    vi.stubGlobal('fetch', exchangeFetch)

    const authStore = useAuthStore()
    const status = await bootstrapAppOriginSession({
      authStore,
      hostname: 'file.nomidocloud.com',
      origin: 'https://file.nomidocloud.com',
      fetchImpl: probeFetch as unknown as typeof fetch
    })

    expect(status).toBe('error')
    expect(appOriginBootstrapState.value).toEqual({
      status: 'error',
      homeId: 'home-99',
      message: 'SSO token expired'
    })
    expect(authStore.userContextReady).toBeNull()
    expect(authService.loginUser).not.toHaveBeenCalled()
  })

  it('mounts NomidocloudAppOriginError in App.vue when blocked and initializes version check on mount', async () => {
    vi.mocked(useLayout).mockReturnValue({
      layout: computed(() => ({ template: '<div data-testid="main-layout" />' })),
      layoutType: computed(() => 'application' as const)
    } as ReturnType<typeof useLayout>)

    appOriginBootstrapState.value = {
      status: 'unauthenticated',
      homeId: 'home-7',
      message: 'Sign in required'
    }

    const currentRoute = mock<RouteLocation>({
      name: 'files',
      path: '/files',
      meta: {}
    })
    const mocks = defaultComponentMocks({ currentRoute })
    const wrapper = shallowMount(App, {
      global: {
        plugins: [
          ...defaultPlugins({
            gettext: false,
            piniaOptions: {
              themeState: { currentTheme: mock<WebThemeType>({ name: 'Nomidocloud File' }) }
            }
          }),
          createGettext({ silent: true })
        ],
        mocks,
        provide: { ...mocks, [routeLocationKey]: currentRoute }
      }
    })

    await nextTick()

    expect(initWebVersionCheck).toHaveBeenCalledTimes(1)
    expect(wrapper.find('nomidocloud-version-update-banner-stub').exists()).toBe(true)
    const errorStub = wrapper.findComponent(NomidocloudAppOriginError)
    expect(errorStub.exists()).toBe(true)
    expect(errorStub.props('status')).toBe('unauthenticated')
    expect(errorStub.props('homeId')).toBe('home-7')
    expect(errorStub.props('message')).toBe('Sign in required')
    expect(wrapper.find('[data-testid="main-layout"]').exists()).toBe(false)

    wrapper.unmount()
  })
})
