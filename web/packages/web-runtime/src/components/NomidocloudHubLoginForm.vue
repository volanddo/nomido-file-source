<template>
  <plain-card
    class="nomidocloud-hub-login"
    :data-state="state"
    :title="$gettext('Sign in to Nomidocloud File')"
    :description="$gettext('Authenticate with your Nomidocloud Hub account or OIDC provider.')"
    icon="shield-user"
  >
    <div v-if="state === 'Loading'" class="flex flex-col items-center gap-3 py-4">
      <oc-spinner :aria-label="$gettext('Signing in')" />
      <p class="my-0 text-sm text-role-on-surface-variant" v-text="$gettext('Signing in...')" />
    </div>

    <div
      v-else-if="state === 'Success'"
      class="text-sm text-role-on-surface"
      data-testid="hub-login-success"
      v-text="$gettext('Signed in successfully. Redirecting...')"
    />

    <form v-else-if="state === 'TwoFactor'" class="flex flex-col gap-4" @submit.prevent="submitTwoFactor">
      <p
        v-if="twoFactorMethod === 'passkey'"
        data-testid="passkey-fallback-hint"
        class="my-0 text-sm text-role-on-surface-variant"
        v-text="$gettext('This account uses a passkey. Enter a backup code or request an email fallback verification code.')"
      />
      <oc-text-input
        id="hub-2fa-code-input"
        v-model="twoFactorCode"
        :label="$gettext('Verification code')"
        :error-message="errorMessage || undefined"
      />
      <oc-button
        v-if="twoFactorMethod === 'passkey'"
        type="button"
        data-testid="request-email-fallback-btn"
        appearance="outline"
        class="w-full"
        @click="requestEmailFallback"
      >
        <span v-text="$gettext('Send email verification code')" />
      </oc-button>
      <p v-if="fallbackNotice" data-testid="email-fallback-notice" class="my-0 text-sm text-role-on-surface-variant" v-text="fallbackNotice" />
      <oc-button appearance="filled" size="large" class="w-full" submit="submit" :disabled="!twoFactorCode.trim()">
        <span v-text="$gettext('Verify')" />
      </oc-button>
      <oc-button appearance="outline" class="w-full" @click="resetToInitial">
        <span v-text="$gettext('Back')" />
      </oc-button>
    </form>

    <form v-else class="flex flex-col gap-4" @submit.prevent="submitHubLogin">
      <div
        v-if="state === 'Error' && errorMessage"
        role="alert"
        data-testid="hub-login-error"
        class="rounded-md bg-role-error-container p-3 text-sm text-role-on-error-container"
        v-text="errorMessage"
      />
      <oc-text-input id="hub-url-input" v-model="hubUrl" :label="$gettext('Hub URL')" />
      <oc-text-input id="nas-id-input" v-model="targetNas" :label="$gettext('NAS ID')" />
      <oc-text-input id="hub-email-input" v-model="email" type="email" :label="$gettext('Email')" />
      <oc-text-input id="hub-password-input" v-model="password" type="password" :label="$gettext('Password')" />
      <oc-button
        appearance="filled"
        size="large"
        data-testid="hub-login-submit"
        class="w-full"
        submit="submit"
        :disabled="!canSubmitCredentials"
      >
        <span v-text="$gettext('Sign in with Nomidocloud Hub')" />
      </oc-button>
      <oc-button
        appearance="outline"
        size="large"
        data-testid="oidc-fallback-btn"
        class="w-full"
        @click="triggerOidcLogin"
      >
        <span v-text="$gettext('Sign in with OIDC')" />
      </oc-button>
    </form>
  </plain-card>
</template>

<script setup lang="ts">
import { computed, ref, unref } from 'vue'
import { useGettext } from 'vue3-gettext'
import {
  queryItemAsString,
  useAuthStore,
  useConfigStore,
  useNomidocloudEntitlementStore,
  useRouteQuery,
  useRouter
} from '@opencloud-eu/web-pkg'
import { OcButton, OcSpinner, OcTextInput } from '@opencloud-eu/design-system/components'
import PlainCard from './PlainCard.vue'
import { authService } from '../services/auth'
import {
  exchangeHubSsoToken,
  extractHubSessionToken,
  HubLoginResponse,
  loginWithHub,
  requestHubSsoToken,
  requestHubTwoFactorEmailFallback,
  verifyHubTwoFactor
} from '../services/auth/nomidocloudHubAuth'

export type HubLoginState = 'Initial' | 'Loading' | 'TwoFactor' | 'Error' | 'Success'

const { $gettext } = useGettext()
const router = useRouter()
const authStore = useAuthStore()
const configStore = useConfigStore()
const entitlementStore = useNomidocloudEntitlementStore()
const redirectUrlQuery = useRouteQuery('redirectUrl')

const state = ref<HubLoginState>('Initial')
const hubUrl = ref('https://nomidocloud.com')
const targetNas = ref('')
const email = ref('')
const password = ref('')
const twoFactorCode = ref('')
const tempToken = ref('')
const twoFactorMethod = ref('')
const errorMessage = ref('')
const fallbackNotice = ref('')

const safeRedirectUrl = computed(() => {
  const raw = queryItemAsString(unref(redirectUrlQuery))
  return raw && raw.startsWith('/') && !raw.startsWith('//') ? raw : '/'
})

const canSubmitCredentials = computed(
  () => !!unref(hubUrl).trim() && !!unref(email).trim() && !!unref(password)
)

const finishHubSession = async (res: HubLoginResponse) => {
  const hubSessionToken = extractHubSessionToken(res)
  if (!hubSessionToken) {
    throw new Error($gettext('Missing Hub session token'))
  }
  const sso = await requestHubSsoToken(unref(hubUrl), hubSessionToken, unref(targetNas))
  const serverUrl = unref(configStore.serverUrl) || window.location.origin
  const session = await exchangeHubSsoToken(serverUrl, sso.token)
  authStore.setAccessToken(session.access_token)
  authStore.setUserContextReady(true)
  if (session.entitlement) {
    entitlementStore.applyStatus(session.entitlement)
  }
  password.value = ''
  twoFactorCode.value = ''
  tempToken.value = ''
  state.value = 'Success'
  await router.replace(unref(safeRedirectUrl))
}

const submitHubLogin = async () => {
  errorMessage.value = ''
  fallbackNotice.value = ''
  state.value = 'Loading'
  try {
    const res = await loginWithHub(unref(hubUrl), unref(email), unref(password))
    if (res.requires_2fa && res.temp_token) {
      tempToken.value = res.temp_token
      twoFactorMethod.value = res.two_factor_method || ''
      state.value = 'TwoFactor'
      return
    }
    await finishHubSession(res)
  } catch (err) {
    errorMessage.value = err instanceof Error ? err.message : $gettext('Hub sign-in failed')
    state.value = 'Error'
  }
}

const submitTwoFactor = async () => {
  errorMessage.value = ''
  state.value = 'Loading'
  try {
    const res = await verifyHubTwoFactor(unref(hubUrl), unref(tempToken), unref(twoFactorCode))
    await finishHubSession(res)
  } catch (err) {
    errorMessage.value = err instanceof Error ? err.message : $gettext('Verification failed')
    state.value = 'TwoFactor'
  }
}

const requestEmailFallback = async () => {
  errorMessage.value = ''
  fallbackNotice.value = ''
  try {
    await requestHubTwoFactorEmailFallback(unref(hubUrl), unref(tempToken))
    fallbackNotice.value = $gettext('Verification code sent to your email.')
  } catch (err) {
    errorMessage.value = err instanceof Error ? err.message : $gettext('Could not send email code')
  }
}

const resetToInitial = () => {
  tempToken.value = ''
  twoFactorCode.value = ''
  twoFactorMethod.value = ''
  errorMessage.value = ''
  fallbackNotice.value = ''
  state.value = 'Initial'
}

const triggerOidcLogin = () => {
  authService.loginUser(unref(safeRedirectUrl))
}
</script>
