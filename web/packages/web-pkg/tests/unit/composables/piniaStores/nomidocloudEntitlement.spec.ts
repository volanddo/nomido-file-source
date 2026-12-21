import { createTestingPinia, getComposableWrapper } from '@opencloud-eu/web-test-helpers'
import { useNomidocloudEntitlementStore } from '../../../../src/composables/piniaStores'

describe('useNomidocloudEntitlementStore', () => {
  beforeEach(() => {
    createTestingPinia({ stubActions: false })
  })

  it('defaults to unlocked before entitlements are loaded', () => {
    getWrapper((store) => {
      expect(store.loaded).toBe(false)
      expect(store.writeAllowed).toBe(true)
      expect(store.isWriteLocked).toBe(false)
      expect(store.entPro).toBe(false)
      expect(store.entTrialEndsAt).toBeNull()
    })
  })

  it('applies pro, trial, and locked states correctly', () => {
    getWrapper((store) => {
      store.applyStatus({
        status: 'pro',
        ent_pro: true,
        ent_trial_ends_at: null,
        write_allowed: true
      })
      expect(store.loaded).toBe(true)
      expect(store.status).toBe('pro')
      expect(store.entPro).toBe(true)
      expect(store.writeAllowed).toBe(true)
      expect(store.isWriteLocked).toBe(false)

      store.applyStatus({
        status: 'trial',
        ent_pro: false,
        ent_trial_ends_at: '2026-12-01T00:00:00Z',
        write_allowed: true
      })
      expect(store.status).toBe('trial')
      expect(store.entPro).toBe(false)
      expect(store.entTrialEndsAt).toBe('2026-12-01T00:00:00Z')
      expect(store.isWriteLocked).toBe(false)

      store.applyStatus({
        status: 'locked',
        ent_pro: false,
        ent_trial_ends_at: '2026-11-01T00:00:00Z',
        write_allowed: false
      })
      expect(store.status).toBe('locked')
      expect(store.writeAllowed).toBe(false)
      expect(store.isWriteLocked).toBe(true)
    })
  })

  it('fetches entitlements from /api/v1/entitlements/status and applies them', async () => {
    let instance!: ReturnType<typeof useNomidocloudEntitlementStore>
    getWrapper((store) => {
      instance = store
    })

    const httpClient = {
      get: vi.fn().mockResolvedValue({
        data: {
          status: 'locked',
          ent_pro: false,
          ent_trial_ends_at: null,
          write_allowed: false
        }
      })
    }

    const dto = await instance.fetchEntitlements(httpClient as any)
    expect(httpClient.get).toHaveBeenCalledWith('/api/v1/entitlements/status')
    expect(dto?.status).toBe('locked')
    expect(instance.loaded).toBe(true)
    expect(instance.isWriteLocked).toBe(true)
  })

  it('keeps writes unlocked when fetching entitlements fails', async () => {
    let instance!: ReturnType<typeof useNomidocloudEntitlementStore>
    getWrapper((store) => {
      instance = store
    })

    const httpClient = {
      get: vi.fn().mockRejectedValue(new Error('network error'))
    }

    const dto = await instance.fetchEntitlements(httpClient as any)
    expect(dto).toBeNull()
    expect(instance.loaded).toBe(false)
    expect(instance.writeAllowed).toBe(true)
    expect(instance.isWriteLocked).toBe(false)
  })

  it('resets back to unloaded unlocked defaults', () => {
    getWrapper((store) => {
      store.applyStatus({
        status: 'locked',
        ent_pro: false,
        ent_trial_ends_at: '2026-11-01T00:00:00Z',
        write_allowed: false
      })
      expect(store.isWriteLocked).toBe(true)

      store.reset()

      expect(store.loaded).toBe(false)
      expect(store.writeAllowed).toBe(true)
      expect(store.isWriteLocked).toBe(false)
      expect(store.entPro).toBe(false)
      expect(store.entTrialEndsAt).toBeNull()
    })
  })
})

function getWrapper(setup: (store: ReturnType<typeof useNomidocloudEntitlementStore>) => void) {
  return getComposableWrapper(
    () => {
      setup(useNomidocloudEntitlementStore())
    },
    { pluginOptions: { pinia: false } }
  )
}
