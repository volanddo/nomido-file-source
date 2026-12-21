<template>
  <plain-shell :title="title">
    <plain-card
      class="nomidocloud-app-origin-error"
      :data-status="status"
      :title="title"
      :description="resolvedMessage"
      :icon="status === 'unauthenticated' ? 'shield-user' : 'error-warning'"
    >
      <div role="alert" data-testid="app-origin-error" class="flex flex-col gap-4">
        <div class="flex flex-col gap-2 sm:flex-row">
          <oc-button
            type="button"
            appearance="filled"
            size="large"
            data-testid="app-origin-retry"
            class="w-full"
            @click="emit('retry')"
          >
            <span v-text="$gettext('Retry')" />
          </oc-button>
          <a
            data-testid="app-origin-home-link"
            :href="homeStatusUrl"
            rel="noopener noreferrer"
            class="inline-flex w-full items-center justify-center rounded-lg border border-role-outline px-4 py-2.5 text-sm font-medium text-role-on-surface hover:bg-role-surface-container-high"
            v-text="homeStatusLabel"
          />
        </div>
      </div>
    </plain-card>
  </plain-shell>
</template>

<script setup lang="ts">
// AGPL-3.0-only — Fail-closed Nomidocloud app-origin session error screen.
import { computed } from 'vue'
import { useGettext } from 'vue3-gettext'
import { resolveHomeStatusUrl } from '@opencloud-eu/web-pkg'
import { OcButton } from '@opencloud-eu/design-system/components'
import PlainShell from './PlainShell.vue'
import PlainCard from './PlainCard.vue'

const props = withDefaults(
  defineProps<{
    status: 'unauthenticated' | 'error'
    homeId?: string | null
    message?: string
  }>(),
  {
    homeId: null,
    message: ''
  }
)

const emit = defineEmits<{
  retry: []
}>()

const { $gettext } = useGettext()

const title = computed(() =>
  props.status === 'unauthenticated'
    ? $gettext('Sign in to Nomidocloud')
    : $gettext('Unable to connect to your Home')
)

const resolvedMessage = computed(() => {
  if (props.message?.trim()) {
    return props.message.trim()
  }
  return props.status === 'unauthenticated'
    ? $gettext('Your Home session is missing or expired. Sign in via Nomidocloud to continue.')
    : $gettext('We could not verify your Home session. Please try again or check your Home status.')
})

const homeStatusUrl = computed(() => resolveHomeStatusUrl(props.homeId))
const homeStatusLabel = computed(() =>
  props.homeId ? $gettext('Open Home status') : $gettext('Open Nomidocloud')
)
</script>
