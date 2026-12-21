import SupportCard from '../../../../src/components/SidebarNav/SupportCard.vue'
import { defaultPlugins, mount } from '@opencloud-eu/web-test-helpers'

describe('SupportCard', () => {
  it('renders nothing and includes no external sponsor or Matomo links', () => {
    const wrapper = mount(SupportCard, {
      global: {
        plugins: [...defaultPlugins()]
      }
    })
    expect(wrapper.findAll('a')).toHaveLength(0)
    expect(wrapper.html()).not.toContain('opencloud.eu')
    expect(wrapper.html()).not.toContain('github.com/sponsors')
    expect(wrapper.html()).not.toContain('mtm_')
  })
})
