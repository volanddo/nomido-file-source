import NomidocloudEntitlementBanner from '../../../src/components/NomidocloudEntitlementBanner.vue'
import { useNomidocloudEntitlementStore } from '@opencloud-eu/web-pkg'
import { defaultPlugins, shallowMount } from '@opencloud-eu/web-test-helpers'
import { nextTick } from 'vue'

describe('NomidocloudEntitlementBanner', () => {
  it('stays hidden when entitlements are unloaded or write-allowed', async () => {
    const wrapper = shallowMount(NomidocloudEntitlementBanner, {
      global: { plugins: [...defaultPlugins({ piniaOptions: { stubActions: false } })] }
    })

    expect(wrapper.find('[role="alert"]').exists()).toBe(false)

    const store = useNomidocloudEntitlementStore()
    store.applyStatus({ status: 'pro', ent_pro: true, write_allowed: true })
    await nextTick()

    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })

  it('renders a non-dismissible alert banner when write-locked', async () => {
    const wrapper = shallowMount(NomidocloudEntitlementBanner, {
      global: { plugins: [...defaultPlugins({ piniaOptions: { stubActions: false } })] }
    })
    const store = useNomidocloudEntitlementStore()
    store.applyStatus({ status: 'locked', ent_pro: false, write_allowed: false })
    await nextTick()

    const banner = wrapper.find('[role="alert"]')
    expect(banner.exists()).toBe(true)
    expect(banner.text()).toContain('Nomidocloud Pro')
    expect(banner.find('button').exists()).toBe(false)
  })
})
