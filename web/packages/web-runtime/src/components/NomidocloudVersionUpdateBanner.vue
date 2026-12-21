<template>
  <div
    v-if="versionUpdateState.outdated"
    class="nomidocloud-version-update-banner flex flex-wrap items-center justify-between gap-3 px-4 py-2 bg-amber-400 text-amber-950 text-sm font-medium"
    role="alert"
    data-testid="version-update-banner"
    :data-reason="versionUpdateState.reason || 'outdated'"
  >
    <div class="flex items-center gap-2">
      <oc-icon
        name="error-warning"
        fill-type="line"
        size="small"
        color="var(--color-amber-950)"
        class="shrink-0"
      />
      <span v-text="displayMessage" />
    </div>
    <div class="flex items-center gap-2">
      <a
        v-if="versionUpdateState.reason === 'persistent-mismatch'"
        data-testid="version-update-status-link"
        :href="homeStatusUrl"
        rel="noopener noreferrer"
        class="underline text-amber-950 font-semibold"
        v-text="$gettext('Home status')"
      />
      <oc-button
        type="button"
        appearance="outline"
        size="small"
        data-testid="version-update-reload"
        :disabled="reloading"
        @click="triggerSafeReload"
      >
        <span v-text="reloading ? $gettext('Reloading...') : $gettext('Reload now')" />
      </oc-button>
    </div>
  </div>
</template>

<script setup lang="ts">
// AGPL-3.0-only — Nomidocloud web build mismatch / HTTP 426 update banner.
import { computed, ref } from 'vue'
import { useGettext } from 'vue3-gettext'
import {
  readAppOriginHomeId,
  resolveHomeStatusUrl,
  versionUpdateState
} from '@opencloud-eu/web-pkg'
import { OcButton, OcIcon } from '@opencloud-eu/design-system/components'

const props = defineProps<{
  reloadFn?: () => void
}>()

const { $gettext } = useGettext()
const reloading = ref(false)

const displayMessage = computed(
  () =>
    versionUpdateState.value.message ||
    $gettext('A newer version of Nomidocloud File is available. Please reload to continue.')
)

const homeStatusUrl = computed(() => resolveHomeStatusUrl(readAppOriginHomeId()))

const triggerSafeReload = async () => {
  if (reloading.value) return
  reloading.value = true
  try {
    if (typeof navigator !== 'undefined' && navigator.serviceWorker?.getRegistrations) {
      const registrations = await navigator.serviceWorker.getRegistrations()
      await Promise.all(registrations.map((reg) => reg.unregister()))
    }
    if (typeof caches !== 'undefined' && caches.keys) {
      const keys = await caches.keys()
      await Promise.all(keys.map((key) => caches.delete(key)))
    }
  } catch {
    // Best-effort cache clearing before reload
  }
  if (props.reloadFn) {
    props.reloadFn()
  } else if (typeof window !== 'undefined' && window.location?.reload) {
    window.location.reload()
  }
}
</script>
