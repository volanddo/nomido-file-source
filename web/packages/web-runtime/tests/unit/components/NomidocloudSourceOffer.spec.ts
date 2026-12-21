import NomidocloudSourceOffer from '../../../src/components/NomidocloudSourceOffer.vue'
import { defaultPlugins, mount } from '@opencloud-eu/web-test-helpers'

describe('NomidocloudSourceOffer', () => {
  const originalBuildId = process.env.VITE_WEB_BUILD_ID

  beforeEach(() => {
    delete process.env.VITE_WEB_BUILD_ID
  })

  afterEach(() => {
    if (originalBuildId === undefined) {
      delete process.env.VITE_WEB_BUILD_ID
    } else {
      process.env.VITE_WEB_BUILD_ID = originalBuildId
    }
  })

  it('renders the repository root when no build id is set', () => {
    const wrapper = mount(NomidocloudSourceOffer, {
      global: {
        plugins: [...defaultPlugins()]
      }
    })
    const link = wrapper.find('a.nomidocloud-source-offer')
    expect(link.exists()).toBe(true)
    expect(link.attributes('href')).toBe('https://github.com/volanddo/nomido-file-source')
    expect(link.attributes('target')).toBe('_blank')
    expect(link.attributes('rel')).toBe('noopener noreferrer')
    expect(link.text()).toContain('AGPL-3.0')
  })

  it('renders the tagged source tree when a release build id is set', () => {
    process.env.VITE_WEB_BUILD_ID = '1.1.0-0123456789ab'
    const wrapper = mount(NomidocloudSourceOffer, {
      global: {
        plugins: [...defaultPlugins()]
      }
    })
    const link = wrapper.find('a.nomidocloud-source-offer')
    expect(link.exists()).toBe(true)
    expect(link.attributes('href')).toBe(
      'https://github.com/volanddo/nomido-file-source/tree/v1.1.0'
    )
    expect(link.attributes('target')).toBe('_blank')
    expect(link.attributes('rel')).toBe('noopener noreferrer')
    expect(link.text()).toContain('AGPL-3.0')
  })
})
