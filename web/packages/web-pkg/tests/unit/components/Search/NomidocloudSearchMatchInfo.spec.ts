import { mock } from 'vitest-mock-extended'
import { createGettext } from 'vue3-gettext'
import { SearchResource } from '@opencloud-eu/web-client'
import { defaultComponentMocks, defaultPlugins, mount } from '@opencloud-eu/web-test-helpers'
import NomidocloudSearchMatchInfo from '../../../../src/components/Search/NomidocloudSearchMatchInfo.vue'

const selectors = {
  root: '.nomidocloud-search-match-info',
  count: '.nomidocloud-search-match-count',
  meaning: '.nomidocloud-search-match-meaning'
}

describe('NomidocloudSearchMatchInfo component', () => {
  it('renders singular match count for count 1', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: 1, nomidoMatchKind: 'keyword' })
    })
    expect(wrapper.find(selectors.root).exists()).toBe(true)
    expect(wrapper.find(selectors.count).text()).toBe('1 match')
    expect(wrapper.find(selectors.meaning).exists()).toBe(false)
  })

  it('renders plural match count for count 5', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: 5, nomidoMatchKind: 'keyword' })
    })
    expect(wrapper.find(selectors.count).text()).toBe('5 matches')
    expect(wrapper.find(selectors.meaning).exists()).toBe(false)
  })

  it('renders Similar meaning tag with lightbulb-flash icon and no count when kind is meaning', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: 0, nomidoMatchKind: 'meaning' })
    })
    expect(wrapper.find(selectors.root).exists()).toBe(true)
    expect(wrapper.find(selectors.count).exists()).toBe(false)
    const meaning = wrapper.find(selectors.meaning)
    expect(meaning.exists()).toBe(true)
    expect(meaning.text()).toContain('Similar meaning')
    expect(wrapper.findComponent({ name: 'OcIcon' }).props('name')).toBe('lightbulb-flash')
  })

  it('renders only match count and no meaning tag when kind is both with count 2', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: 2, nomidoMatchKind: 'both' })
    })
    expect(wrapper.find(selectors.count).text()).toBe('2 matches')
    expect(wrapper.find(selectors.meaning).exists()).toBe(false)
  })

  it('renders nothing when kind is empty and count is 0', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: 0, nomidoMatchKind: '' })
    })
    expect(wrapper.find(selectors.root).exists()).toBe(false)
  })

  it('renders nothing when match props are missing', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: undefined, nomidoMatchKind: undefined })
    })
    expect(wrapper.find(selectors.root).exists()).toBe(false)
  })

  it('ignores unknown match kind', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: 0, nomidoMatchKind: 'evil' as any })
    })
    expect(wrapper.find(selectors.meaning).exists()).toBe(false)
    expect(wrapper.find(selectors.root).exists()).toBe(false)
  })

  it('ignores non-numeric count containing HTML markup', () => {
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: '<b>1</b>' as any, nomidoMatchKind: '' })
    })
    expect(wrapper.find(selectors.root).exists()).toBe(false)
    expect(wrapper.find('b').exists()).toBe(false)
  })

  it('renders translated count containing HTML markup as plain text via v-text', () => {
    const language = createGettext({
      translations: {
        en: {
          '%{count} match': ['<b>%{count}</b> match', '<b>%{count}</b> matches']
        }
      },
      defaultLanguage: 'en',
      silent: true
    })
    const { wrapper } = getWrapper({
      resource: mock<SearchResource>({ nomidoMatchCount: 1, nomidoMatchKind: 'keyword' }),
      language
    })
    expect(wrapper.find('b').exists()).toBe(false)
    expect(wrapper.find(selectors.count).text()).toBe('<b>1</b> match')
  })
})

function getWrapper({
  resource,
  language = undefined
}: {
  resource: SearchResource
  language?: ReturnType<typeof createGettext>
}) {
  const mocks = defaultComponentMocks()
  return {
    wrapper: mount(NomidocloudSearchMatchInfo, {
      props: { resource },
      global: {
        mocks,
        provide: mocks,
        plugins: language ? [...defaultPlugins({ gettext: false }), language] : [...defaultPlugins()]
      }
    })
  }
}
