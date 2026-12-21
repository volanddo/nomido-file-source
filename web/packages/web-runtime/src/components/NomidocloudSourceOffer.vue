<template>
  <a
    class="nomidocloud-source-offer text-xs text-role-on-surface-variant hover:underline"
    :href="sourceUrl"
    target="_blank"
    rel="noopener noreferrer"
    v-text="$gettext('Source code (AGPL-3.0)')"
  />
</template>

<script setup lang="ts">
// AGPL-3.0 §13 corresponding source offer for modified network-accessible software.
import { getWebBuildId } from '@opencloud-eu/web-pkg'
import { resolveNomidocloudSourceUrl } from '../helpers/nomidocloudSourceUrl'

const sourceUrl = resolveNomidocloudSourceUrl(getWebBuildId())
</script>
