import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import type { HttpClient } from '../../http'

export type NomidocloudEntitlementState = 'pro' | 'trial' | 'locked'

export interface NomidocloudEntitlementDto {
  status?: NomidocloudEntitlementState | string
  ent_pro?: boolean
  entPro?: boolean
  ent_trial_ends_at?: string | number | null
  entTrialEndsAt?: string | number | null
  write_allowed?: boolean
  writeAllowed?: boolean
}

function normalizeEntitlementState(
  rawStatus: string | undefined,
  entPro: boolean,
  writeAllowed: boolean
): NomidocloudEntitlementState {
  if (rawStatus === 'pro' || rawStatus === 'trial' || rawStatus === 'locked') {
    return rawStatus
  }
  if (entPro || rawStatus === 'active') {
    return 'pro'
  }
  return writeAllowed ? 'trial' : 'locked'
}

export const useNomidocloudEntitlementStore = defineStore('nomidocloudEntitlement', () => {
  const status = ref<NomidocloudEntitlementState>('trial')
  const entPro = ref(false)
  const entTrialEndsAt = ref<string | number | null>(null)
  // Default to unlocked until the server reports an entitlement status so local-only
  // instances and existing component tests without an entitlement payload remain writable.
  const writeAllowed = ref(true)
  const loaded = ref(false)

  const isWriteLocked = computed(() => loaded.value && !writeAllowed.value)

  const applyStatus = (dto: NomidocloudEntitlementDto) => {
    const pro = Boolean(dto.ent_pro ?? dto.entPro ?? false)
    const trialEndsAt = dto.ent_trial_ends_at ?? dto.entTrialEndsAt ?? null
    const rawWriteAllowed = dto.write_allowed ?? dto.writeAllowed
    const allowed =
      rawWriteAllowed !== undefined
        ? Boolean(rawWriteAllowed)
        : pro || dto.status === 'trial' || dto.status === 'pro' || dto.status === 'active'

    entPro.value = pro
    entTrialEndsAt.value = trialEndsAt
    writeAllowed.value = allowed
    status.value = normalizeEntitlementState(dto.status, pro, allowed)
    loaded.value = true
  }

  const fetchEntitlements = async (
    httpClient: Pick<HttpClient, 'get'>
  ): Promise<NomidocloudEntitlementDto | null> => {
    try {
      const response = await httpClient.get<NomidocloudEntitlementDto>('/api/v1/entitlements/status')
      if (response?.data) {
        applyStatus(response.data)
        return response.data
      }
      return null
    } catch {
      return null
    }
  }

  const reset = () => {
    status.value = 'trial'
    entPro.value = false
    entTrialEndsAt.value = null
    writeAllowed.value = true
    loaded.value = false
  }

  return {
    status,
    entPro,
    entTrialEndsAt,
    writeAllowed,
    loaded,
    isWriteLocked,
    fetchEntitlements,
    applyStatus,
    reset
  }
})

export type NomidocloudEntitlementStore = ReturnType<typeof useNomidocloudEntitlementStore>
