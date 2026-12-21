<template>
  <div id="web" class="bg-role-chrome h-dvh max-h-dvh overflow-y-hidden">
    <oc-hidden-announcer :announcement="announcement" level="polite" />
    <skip-to target="web-content-main">
      <span v-text="$gettext('Skip to main')" />
    </skip-to>
    <nomidocloud-version-update-banner />
    <nomidocloud-app-origin-error
      v-if="isAppOriginBlocked"
      :status="appOriginBootstrapState.status === 'unauthenticated' ? 'unauthenticated' : 'error'"
      :home-id="appOriginBootstrapState.homeId"
      :message="appOriginBootstrapState.message"
      @retry="retryAppOriginBootstrap"
    />
    <div
      v-else-if="isAppOriginLoading"
      class="flex h-full items-center justify-center p-4"
      data-testid="app-origin-loading"
    >
      <oc-spinner :aria-label="$gettext('Connecting to your Home')" />
    </div>
    <component :is="layout" v-else></component>
    <modal-wrapper />
    <div id="app-runtime-drop" />
  </div>
</template>
<script setup lang="ts">
import SkipTo from './components/SkipTo.vue'
import ModalWrapper from './components/ModalWrapper.vue'
import NomidocloudAppOriginError from './components/NomidocloudAppOriginError.vue'
import NomidocloudVersionUpdateBanner from './components/NomidocloudVersionUpdateBanner.vue'
import { useLayout } from './composables/layout'
import { useGuestSessionExpiryWarning } from './composables/guestLink'
import {
  appOriginBootstrapState,
  bootstrapAppOriginSession
} from './container/nomidocloudAppOriginBootstrap'
import { computed, onMounted, ref, unref, watch } from 'vue'
import { additionalTranslations } from './helpers/additionalTranslations' // eslint-disable-line
import {
  eventBus,
  initWebVersionCheck,
  isAppOriginHost,
  isLocationSpacesActive,
  useAuthStore,
  useNomidocloudEntitlementStore,
  useRouter,
  useSideBar,
  useThemeStore
} from '@opencloud-eu/web-pkg'
import { OcSpinner } from '@opencloud-eu/design-system/components'
import { RouteLocation, useRoute } from 'vue-router'
import { storeToRefs } from 'pinia'
import { useGettext } from 'vue3-gettext'

const themeStore = useThemeStore()
const authStore = useAuthStore()
const entitlementStore = useNomidocloudEntitlementStore()
const language = useGettext()
const { $gettext } = language
const { currentTheme } = storeToRefs(themeStore)

const router = useRouter()
const route = useRoute()
const { layout, layoutType } = useLayout({ router })

const isAppOriginBlocked = computed(
  () =>
    appOriginBootstrapState.value.status === 'unauthenticated' ||
    appOriginBootstrapState.value.status === 'error'
)
const isAppOriginLoading = computed(() => appOriginBootstrapState.value.status === 'loading')

const retryAppOriginBootstrap = () => {
  return bootstrapAppOriginSession({
    authStore,
    entitlementStore,
    router
  })
}

const hideSplashLoader = () => {
  const loader = document.getElementById('splash-loading')
  if (loader && !loader.classList.contains('splash-hide')) {
    loader.classList.add('splash-hide')
  }
}

const { onInitialLoad } = useSideBar()
onInitialLoad()

useGuestSessionExpiryWarning()

const announcement = ref<string>()
let isRouteDocumentTitle = false

const extractPageTitleFromRoute = (route: RouteLocation) => {
  const routeTitle = route.meta.title ? $gettext(route.meta.title.toString()) : undefined
  if (!routeTitle) {
    return
  }
  const glue = ' - '
  const titleSegments = [routeTitle]
  return {
    shortDocumentTitle: titleSegments.join(glue),
    fullDocumentTitle: [...titleSegments, unref(currentTheme).name].join(glue)
  }
}

function announceRouteChange({
  shortDocumentTitle,
  fullDocumentTitle
}: {
  shortDocumentTitle: string
  fullDocumentTitle: string
}) {
  document.title = fullDocumentTitle
  announcement.value = $gettext('Navigated to %{ pageTitle }', { pageTitle: shortDocumentTitle })
}

function onPathChange() {
  isRouteDocumentTitle = false
  if (
    isLocationSpacesActive(router, 'files-spaces-generic') &&
    !isLocationSpacesActive(router, 'files-spaces-projects')
  ) {
    // generic space has its own logic to set the document title
    return
  }

  const extracted = extractPageTitleFromRoute(unref(route))
  if (extracted) {
    isRouteDocumentTitle = true
    announceRouteChange(extracted)
  }
}

function onDocumentTitleChanged(payload: {
  shortDocumentTitle: string
  fullDocumentTitle: string
}) {
  isRouteDocumentTitle = false
  announceRouteChange(payload)
}

watch(
  () => language.current,
  () => {
    if (!isRouteDocumentTitle) {
      return
    }
    // re-translate the route based title, without announcing a navigation
    const extracted = extractPageTitleFromRoute(unref(route))
    if (extracted) {
      document.title = extracted.fullDocumentTitle
    }
  }
)

watch(
  isAppOriginBlocked,
  (blocked) => {
    if (blocked) {
      hideSplashLoader()
    }
  },
  { immediate: true }
)

onMounted(() => {
  eventBus.subscribe('runtime.router.path-chaged.after', onPathChange)
  eventBus.subscribe('runtime.documentTitle.changed', onDocumentTitleChanged)

  initWebVersionCheck()
  if (isAppOriginHost() && appOriginBootstrapState.value.status === 'inactive') {
    void retryAppOriginBootstrap()
  }

  if (unref(layoutType) !== 'application') {
    hideSplashLoader()
  }
})
</script>
