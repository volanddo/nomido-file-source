/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import NomidocloudPlaintextHttpWarning from './NomidocloudPlaintextHttpWarning.vue'
import { defaultPlugins, mount } from '@opencloud-eu/web-test-helpers'
import { nextTick } from 'vue'

describe('NomidocloudPlaintextHttpWarning', () => {
  it('remains hidden for HTTPS and loopback HTTP URLs (Initial/Hidden state)', () => {
    for (const url of [
      '',
      'https://192.168.1.50:8090',
      'http://localhost:8090',
      'http://127.0.0.1:8090',
      'http://[::1]:8090'
    ]) {
      const wrapper = mount(NomidocloudPlaintextHttpWarning, {
        props: { url },
        global: { plugins: [...defaultPlugins()] }
      })
      expect(wrapper.find('[role="alert"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="plaintext-http-acknowledge"]').exists()).toBe(false)
    }
  })

  it('renders warning alert and acknowledge button for plaintext non-loopback HTTP URLs', () => {
    const wrapper = mount(NomidocloudPlaintextHttpWarning, {
      props: { url: 'http://192.168.1.50:8090' },
      global: { plugins: [...defaultPlugins()] }
    })

    const alert = wrapper.find('[role="alert"]')
    expect(alert.exists()).toBe(true)
    expect(alert.attributes('data-state')).toBe('warning')
    expect(alert.text()).toContain('unencrypted HTTP')

    const button = wrapper.find('[data-testid="plaintext-http-acknowledge"]')
    expect(button.exists()).toBe(true)
    expect(button.text()).toContain('Continue anyway')
  })

  it('emits acknowledge and hides the warning once acknowledged, resetting when url changes', async () => {
    const wrapper = mount(NomidocloudPlaintextHttpWarning, {
      props: { url: 'http://192.168.1.50:8090' },
      global: { plugins: [...defaultPlugins()] }
    })

    await wrapper.find('[data-testid="plaintext-http-acknowledge"]').trigger('click')
    await nextTick()

    expect(wrapper.emitted('acknowledge')).toEqual([['http://192.168.1.50:8090']])
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)

    await wrapper.setProps({ url: 'http://nomido.local:8090' })
    await nextTick()
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
  })
})
