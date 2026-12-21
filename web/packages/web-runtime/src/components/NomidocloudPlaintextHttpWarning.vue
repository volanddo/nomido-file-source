<template>
  <div
    v-if="showWarning"
    class="nomidocloud-plaintext-http-warning flex flex-wrap items-center justify-between gap-3 px-4 py-2 bg-amber-400 text-amber-950 text-sm font-medium"
    role="alert"
    data-state="warning"
  >
    <div class="flex items-center gap-2">
      <oc-icon
        name="error-warning"
        fill-type="line"
        size="small"
        color="var(--color-amber-950)"
        class="shrink-0"
      />
      <span
        v-text="
          $gettext(
            'You are connecting over unencrypted HTTP on your local network. Traffic to this host is not encrypted with TLS.'
          )
        "
      />
    </div>
    <oc-button
      type="button"
      appearance="outline"
      size="small"
      data-testid="plaintext-http-acknowledge"
      @click="acknowledgeWarning"
    >
      <span v-text="$gettext('Continue anyway')" />
    </oc-button>
  </div>
</template>

<script setup lang="ts">
// AGPL-3.0-only — Nomidocloud plaintext LAN HTTP warning banner.
import { computed, ref, watch } from 'vue'
import { useGettext } from 'vue3-gettext'
import { isPlaintextNonLoopbackHttpUrl } from '@opencloud-eu/web-pkg'
import { OcButton, OcIcon } from '@opencloud-eu/design-system/components'

const props = withDefaults(
  defineProps<{
    url?: string
    acknowledged?: boolean
  }>(),
  {
    url: '',
    acknowledged: false
  }
)

const emit = defineEmits<{
  acknowledge: [url: string]
}>()

const { $gettext } = useGettext()
const localAcknowledged = ref(false)

watch(
  () => props.url,
  () => {
    localAcknowledged.value = false
  }
)

const isPlaintext = computed(() => isPlaintextNonLoopbackHttpUrl(props.url))
const isAcknowledged = computed(() => props.acknowledged || localAcknowledged.value)
const showWarning = computed(() => isPlaintext.value && !isAcknowledged.value)

const acknowledgeWarning = () => {
  localAcknowledged.value = true
  emit('acknowledge', props.url)
}
</script>
