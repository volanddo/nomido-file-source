<template>
  <div
    v-if="count > 0 || isMeaningOnly"
    class="nomidocloud-search-match-info flex items-center gap-2 mt-1 text-sm"
  >
    <span v-if="count > 0" class="nomidocloud-search-match-count" v-text="countText" />
    <oc-tag
      v-if="isMeaningOnly"
      class="nomidocloud-search-match-meaning"
      size="xsmall"
      :rounded="true"
    >
      <oc-icon name="lightbulb-flash" size="xsmall" />
      <span v-text="$gettext('Similar meaning')" />
    </oc-tag>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useGettext } from 'vue3-gettext'
import { SearchResource } from '@opencloud-eu/web-client'

const props = defineProps<{ resource: SearchResource }>()

const { $ngettext, $gettext } = useGettext()

const count = computed(() => {
  const raw = props.resource?.nomidoMatchCount
  return typeof raw === 'number' && Number.isInteger(raw) && raw > 0 ? raw : 0
})

const isMeaningOnly = computed(() => props.resource?.nomidoMatchKind === 'meaning')

const countText = computed(() =>
  $ngettext('%{count} match', '%{count} matches', count.value, { count: count.value.toString() })
)
</script>
