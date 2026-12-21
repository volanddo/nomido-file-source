import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, RouterLinkStub } from '@vue/test-utils'
import { mock } from 'vitest-mock-extended'
import { ref, shallowRef } from 'vue'
import { RouteLocationNormalizedLoaded, Router } from 'vue-router'
import { debounce } from 'lodash-es'
import {
  defaultComponentMocks,
  defaultPlugins,
  mount,
  writable
} from '@opencloud-eu/web-test-helpers'
import SearchBar from '../../../src/portals/SearchBar.vue'
import { SEARCH_DEBOUNCE_MS } from '../../../src/nomidocloudSearchConfig'
import { useAvailableProviders } from '../../../src/composables'

vi.mock('lodash-es', () => ({
  debounce: vi.fn((fn) => {
    fn.cancel = vi.fn()
    return fn
  }),
  kebabCase: (fn: unknown) => fn
}))
vi.mock('../../../src/composables/useAvailableProviders')
vi.mock('@opencloud-eu/web-pkg', async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  useIsAppActive: () => false
}))

enableAutoUnmount(afterEach)

describe('SearchBar debounce configuration', () => {
  it('uses SEARCH_DEBOUNCE_MS (150ms) for search debounce', () => {
    expect(SEARCH_DEBOUNCE_MS).toBe(150)

    vi.mocked(useAvailableProviders).mockReturnValue(ref([]))

    const currentRoute = shallowRef<RouteLocationNormalizedLoaded>({
      ...mock<RouteLocationNormalizedLoaded>(),
      name: 'files-spaces-generic',
      path: '/files-spaces-generic',
      query: {
        term: '',
        provider: ''
      }
    })
    const componentMocks = defaultComponentMocks({ currentRoute: currentRoute.value })
    writable(componentMocks.$router as Router).currentRoute = currentRoute

    mount(SearchBar, {
      global: {
        plugins: [
          ...defaultPlugins({
            piniaOptions: { authState: { userContextReady: true } }
          })
        ],
        mocks: componentMocks,
        renderStubDefaultSlot: true,
        provide: { ...componentMocks },
        stubs: {
          'router-link': RouterLinkStub
        }
      }
    })

    expect(debounce).toHaveBeenCalledWith(expect.any(Function), SEARCH_DEBOUNCE_MS)
  })
})
