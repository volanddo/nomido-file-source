import NomidocloudHubLoginForm from '../../../src/components/NomidocloudHubLoginForm.vue'
import { authService } from '../../../src/services/auth'
import { useAuthStore, useNomidocloudEntitlementStore, useRouteQuery } from '@opencloud-eu/web-pkg'
import { defaultComponentMocks, defaultPlugins, shallowMount } from '@opencloud-eu/web-test-helpers'
import { flushPromises } from '@vue/test-utils'
import { ref } from 'vue'

vi.mock('../../../src/services/auth', () => ({
  authService: {
    loginUser: vi.fn()
  }
}))

vi.mock('@opencloud-eu/web-pkg', async (importOriginal) => ({
  ...(await importOriginal<any>()),
  useRouteQuery: vi.fn(() => ref('/files/spaces/personal'))
}))

describe('NomidocloudHubLoginForm', () => {
  const fetchMock = vi.fn()

  beforeEach(() => {
    fetchMock.mockReset()
    vi.stubGlobal('fetch', fetchMock)
    vi.mocked(authService.loginUser).mockReset()
    vi.mocked(useRouteQuery).mockReturnValue(ref('/files/spaces/personal') as any)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('starts in Initial state and triggers OIDC fallback with safe redirectUrl', async () => {
    const wrapper = mountForm()
    expect(wrapper.attributes('data-state')).toBe('Initial')

    await wrapper.find('[data-testid="oidc-fallback-btn"]').trigger('click')
    expect(authService.loginUser).toHaveBeenCalledWith('/files/spaces/personal')
  })

  it('signs in through Hub SSO, updates auth and entitlement stores, and navigates', async () => {
    fetchMock
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ api_key: 'hub-sess-1', requires_2fa: false })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ token: 'sso-jwt', expires_in: 300 })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          access_token: 'nas-access-jwt',
          entitlement: { status: 'locked', ent_pro: false, write_allowed: false }
        })
      })

    const mocks = defaultComponentMocks()
    const wrapper = mountForm(mocks)
    const vm = wrapper.vm as any
    vm.hubUrl = 'https://nomidocloud.com'
    vm.targetNas = 'home-nas'
    vm.email = 'user@example.com'
    vm.password = 's3cr3t'
    await wrapper.vm.$nextTick()

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(wrapper.attributes('data-state')).toBe('Success')
    const authStore = useAuthStore()
    const entitlementStore = useNomidocloudEntitlementStore()
    expect(authStore.accessToken).toBe('nas-access-jwt')
    expect(authStore.userContextReady).toBe(true)
    expect(entitlementStore.isWriteLocked).toBe(true)
    expect(mocks.$router.replace).toHaveBeenCalledWith('/files/spaces/personal')
  })

  it('handles TwoFactor state with passkey backup/email fallback hint', async () => {
    fetchMock
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          requires_2fa: true,
          temp_token: 'tmp-2fa',
          two_factor_method: 'passkey'
        })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ message: 'sent' })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ api_key: 'hub-sess-2fa' })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ token: 'sso-jwt-2fa', expires_in: 300 })
      })
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          access_token: 'nas-jwt-2fa',
          entitlement: { status: 'pro', ent_pro: true, write_allowed: true }
        })
      })

    const wrapper = mountForm()
    const vm = wrapper.vm as any
    vm.email = 'user@example.com'
    vm.password = 's3cr3t'
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(wrapper.attributes('data-state')).toBe('TwoFactor')
    expect(wrapper.find('[data-testid="passkey-fallback-hint"]').exists()).toBe(true)

    await wrapper.find('[data-testid="request-email-fallback-btn"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="email-fallback-notice"]').exists()).toBe(true)

    vm.twoFactorCode = 'BACKUP-1234'
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(wrapper.attributes('data-state')).toBe('Success')
    expect(useAuthStore().accessToken).toBe('nas-jwt-2fa')
    expect(useNomidocloudEntitlementStore().isWriteLocked).toBe(false)
  })

  it('transitions to Error state when login fails', async () => {
    fetchMock.mockResolvedValueOnce({
      ok: false,
      status: 401,
      json: async () => ({ error: 'INVALID_CREDENTIALS', message: 'Invalid email or password' })
    })

    const wrapper = mountForm()
    const vm = wrapper.vm as any
    vm.email = 'user@example.com'
    vm.password = 'wrong'
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(wrapper.attributes('data-state')).toBe('Error')
    expect(wrapper.find('[data-testid="hub-login-error"]').text()).toContain(
      'Invalid email or password'
    )
  })

  it('stays in TwoFactor state with inline error when 2FA verification fails', async () => {
    fetchMock
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          requires_2fa: true,
          temp_token: 'tmp-2fa',
          two_factor_method: 'totp'
        })
      })
      .mockResolvedValueOnce({
        ok: false,
        status: 401,
        json: async () => ({ error: 'INVALID_2FA_CODE', message: 'Invalid verification code' })
      })

    const wrapper = mountForm()
    const vm = wrapper.vm as any
    vm.email = 'user@example.com'
    vm.password = 's3cr3t'
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(wrapper.attributes('data-state')).toBe('TwoFactor')

    vm.twoFactorCode = '000000'
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(wrapper.attributes('data-state')).toBe('TwoFactor')
    expect(wrapper.find('#hub-2fa-code-input').exists()).toBe(true)
    expect(wrapper.findComponent({ name: 'OcTextInput' }).props('errorMessage')).toBe(
      'Invalid verification code'
    )
  })

  it('stays in TwoFactor state and surfaces error when email fallback request fails', async () => {
    fetchMock
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          requires_2fa: true,
          temp_token: 'tmp-2fa',
          two_factor_method: 'passkey'
        })
      })
      .mockResolvedValueOnce({
        ok: false,
        status: 429,
        json: async () => ({ error: 'TOO_MANY_REQUESTS', message: 'Too many requests' })
      })

    const wrapper = mountForm()
    const vm = wrapper.vm as any
    vm.email = 'user@example.com'
    vm.password = 's3cr3t'
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    await wrapper.find('[data-testid="request-email-fallback-btn"]').trigger('click')
    await flushPromises()

    expect(wrapper.attributes('data-state')).toBe('TwoFactor')
    expect(wrapper.find('[data-testid="email-fallback-notice"]').exists()).toBe(false)
    expect(wrapper.findComponent({ name: 'OcTextInput' }).props('errorMessage')).toBe(
      'Too many requests'
    )
  })
})

function mountForm(mocks = defaultComponentMocks()) {
  return shallowMount(NomidocloudHubLoginForm, {
    global: {
      renderStubDefaultSlot: true,
      plugins: [...defaultPlugins({ piniaOptions: { stubActions: false } })],
      mocks,
      provide: mocks
    }
  })
}
