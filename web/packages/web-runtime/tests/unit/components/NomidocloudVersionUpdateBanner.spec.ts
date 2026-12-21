/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import NomidocloudVersionUpdateBanner from '../../../src/components/NomidocloudVersionUpdateBanner.vue'
import { resetWebVersionCheckForTests, versionUpdateState } from '@opencloud-eu/web-pkg'
import { defaultPlugins, mount } from '@opencloud-eu/web-test-helpers'
import { flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'

describe('NomidocloudVersionUpdateBanner', () => {
  beforeEach(() => {
    resetWebVersionCheckForTests()
  })

  afterEach(() => {
    resetWebVersionCheckForTests()
    vi.restoreAllMocks()
  })

  it('remains hidden when versionUpdateState.outdated is false', () => {
    const wrapper = mount(NomidocloudVersionUpdateBanner, {
      global: { plugins: [...defaultPlugins()] }
    })

    expect(wrapper.find('[data-testid="version-update-banner"]').exists()).toBe(false)
  })

  it('renders banner when outdated and performs safe cache-clearing reload on click', async () => {
    const unregisterMock = vi.fn().mockResolvedValue(true)
    const cacheDeleteMock = vi.fn().mockResolvedValue(true)
    const reloadMock = vi.fn()

    vi.stubGlobal('navigator', {
      ...window.navigator,
      serviceWorker: {
        getRegistrations: vi.fn().mockResolvedValue([{ unregister: unregisterMock }])
      }
    })
    vi.stubGlobal('caches', {
      keys: vi.fn().mockResolvedValue(['nomido-cache-v1']),
      delete: cacheDeleteMock
    })

    const wrapper = mount(NomidocloudVersionUpdateBanner, {
      props: { reloadFn: reloadMock },
      global: { plugins: [...defaultPlugins()] }
    })

    versionUpdateState.value = {
      outdated: true,
      message: 'Please reload to use the latest Nomidocloud File.',
      reason: 'client-outdated'
    }
    await nextTick()

    const banner = wrapper.find('[data-testid="version-update-banner"]')
    expect(banner.exists()).toBe(true)
    expect(banner.attributes('data-reason')).toBe('client-outdated')
    expect(banner.text()).toContain('Please reload to use the latest Nomidocloud File.')
    expect(wrapper.find('[data-testid="version-update-status-link"]').exists()).toBe(false)

    await wrapper.find('[data-testid="version-update-reload"]').trigger('click')
    await flushPromises()

    expect(unregisterMock).toHaveBeenCalledTimes(1)
    expect(cacheDeleteMock).toHaveBeenCalledWith('nomido-cache-v1')
    expect(reloadMock).toHaveBeenCalledTimes(1)
    vi.unstubAllGlobals()
  })

  it('displays Home status link on persistent-mismatch', async () => {
    const wrapper = mount(NomidocloudVersionUpdateBanner, {
      global: { plugins: [...defaultPlugins()] }
    })

    versionUpdateState.value = {
      outdated: true,
      message: 'Persistent build mismatch detected.',
      reason: 'persistent-mismatch'
    }
    await nextTick()

    const link = wrapper.find('[data-testid="version-update-status-link"]')
    expect(link.exists()).toBe(true)
    expect(link.attributes('href')).toBe('https://nomidocloud.com')
  })
})
