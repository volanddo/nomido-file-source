/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import NomidocloudAppOriginError from '../../../src/components/NomidocloudAppOriginError.vue'
import { defaultPlugins, mount } from '@opencloud-eu/web-test-helpers'

describe('NomidocloudAppOriginError', () => {
  it('renders fail-closed unauthenticated state with Home status link and no password/OIDC form', () => {
    const wrapper = mount(NomidocloudAppOriginError, {
      props: {
        status: 'unauthenticated',
        homeId: 'home-123',
        message: 'Sign in to Nomidocloud to continue'
      },
      global: { plugins: [...defaultPlugins()] }
    })

    const alert = wrapper.find('[data-testid="app-origin-error"]')
    expect(alert.exists()).toBe(true)
    expect(wrapper.find('.nomidocloud-app-origin-error').attributes('data-status')).toBe(
      'unauthenticated'
    )
    expect(wrapper.text()).toContain('Sign in to Nomidocloud to continue')

    const homeLink = wrapper.find('[data-testid="app-origin-home-link"]')
    expect(homeLink.exists()).toBe(true)
    expect(homeLink.attributes('href')).toBe('https://home.nomidocloud.com/?home=home-123')

    // Never fall back to OpenCloud password login or OIDC redirect controls
    expect(wrapper.find('input[type="password"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="oidc-fallback-btn"]').exists()).toBe(false)
  })

  it('renders error state with portal fallback when homeId is absent and emits retry on click', async () => {
    const wrapper = mount(NomidocloudAppOriginError, {
      props: {
        status: 'error',
        homeId: null,
        message: 'Unexpected status 502 from /__nomido/session'
      },
      global: { plugins: [...defaultPlugins()] }
    })

    expect(wrapper.find('.nomidocloud-app-origin-error').attributes('data-status')).toBe('error')
    expect(wrapper.text()).toContain('Unexpected status 502 from /__nomido/session')
    expect(wrapper.find('[data-testid="app-origin-home-link"]').attributes('href')).toBe(
      'https://nomidocloud.com'
    )

    await wrapper.find('[data-testid="app-origin-retry"]').trigger('click')
    expect(wrapper.emitted('retry')).toHaveLength(1)
  })
})
