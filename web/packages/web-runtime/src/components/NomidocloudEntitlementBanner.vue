<template>
  <div
    v-if="isWriteLocked"
    class="nomidocloud-entitlement-banner flex items-center gap-2 px-4 py-2 bg-amber-400 text-amber-950 text-sm font-medium"
    role="alert"
  >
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
          'Your Nomidocloud trial has ended. You can still browse and download files, while uploads and writes require Nomidocloud Pro.'
        )
      "
    />
  </div>
</template>

<script setup lang="ts">
import { storeToRefs } from 'pinia'
import { useGettext } from 'vue3-gettext'
import { useNomidocloudEntitlementStore } from '@opencloud-eu/web-pkg'
import { OcIcon } from '@opencloud-eu/design-system/components'

const { $gettext } = useGettext()
const entitlementStore = useNomidocloudEntitlementStore()
const { isWriteLocked } = storeToRefs(entitlementStore)
</script>
