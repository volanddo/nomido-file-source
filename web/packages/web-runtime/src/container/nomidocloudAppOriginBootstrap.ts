/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { ref } from 'vue'
import { Router } from 'vue-router'
import {
  AuthStore,
  ConfigStore,
  isAppOriginHost,
  probeAppOriginSession,
  readAppOriginHomeId,
  useNomidocloudEntitlementStore
} from '@opencloud-eu/web-pkg'
import { exchangeHubSsoToken } from '../services/auth/nomidocloudHubAuth'

export type AppOriginBootstrapStatus =
  'inactive' | 'loading' | 'authenticated' | 'unauthenticated' | 'error'

export interface AppOriginBootstrapState {
  status: AppOriginBootstrapStatus
  homeId: string | null
  message: string
}

export interface BootstrapAppOriginOptions {
  authStore: AuthStore
  entitlementStore?: ReturnType<typeof useNomidocloudEntitlementStore>
  router?: Router
  configStore?: ConfigStore
  fetchImpl?: typeof fetch
  hostname?: string
  origin?: string
}

export const appOriginBootstrapState = ref<AppOriginBootstrapState>({
  status: 'inactive',
  homeId: null,
  message: ''
})

let inFlightAppOriginBootstrap: Promise<AppOriginBootstrapStatus> | null = null

export const resetAppOriginBootstrapForTests = (): void => {
  inFlightAppOriginBootstrap = null
  appOriginBootstrapState.value = {
    status: 'inactive',
    homeId: null,
    message: ''
  }
}

/**
 * Bootstraps an app-origin session via same-origin `/__nomido/session` without
 * triggering OpenCloud's external OIDC redirect, failing closed on error.
 */
export const bootstrapAppOriginSession = async (
  options: BootstrapAppOriginOptions
): Promise<AppOriginBootstrapStatus> => {
  if (!isAppOriginHost(options.hostname)) {
    appOriginBootstrapState.value = { status: 'inactive', homeId: null, message: '' }
    return 'inactive'
  }

  if (inFlightAppOriginBootstrap) {
    return inFlightAppOriginBootstrap
  }

  const run = async (): Promise<AppOriginBootstrapStatus> => {
    appOriginBootstrapState.value = {
      status: 'loading',
      homeId: readAppOriginHomeId(),
      message: ''
    }

    const probe = await probeAppOriginSession(options.fetchImpl)
    if (probe.status !== 'authenticated') {
      options.authStore.clearUserContext()
      appOriginBootstrapState.value = {
        status: probe.status,
        homeId: probe.homeId,
        message: probe.message
      }
      return probe.status
    }

    const targetOrigin =
      options.origin || (typeof window !== 'undefined' ? window.location.origin : '')
    try {
      const session = await exchangeHubSsoToken(targetOrigin, probe.session.token)
      options.authStore.setAccessToken(session.access_token)
      options.authStore.setUserContextReady(true)
      if (session.entitlement && options.entitlementStore) {
        options.entitlementStore.applyStatus(session.entitlement)
      }
      appOriginBootstrapState.value = {
        status: 'authenticated',
        homeId: probe.session.home_id,
        message: ''
      }
      const currentRoute = options.router?.currentRoute?.value
      if (options.router && currentRoute?.path === '/login') {
        const rawRedirect =
          typeof currentRoute.query?.redirectUrl === 'string' ? currentRoute.query.redirectUrl : '/'
        const safeTarget =
          rawRedirect.startsWith('/') && !rawRedirect.startsWith('//') ? rawRedirect : '/'
        await options.router.replace(safeTarget)
      }
      return 'authenticated'
    } catch (error) {
      options.authStore.clearUserContext()
      appOriginBootstrapState.value = {
        status: 'error',
        homeId: probe.session.home_id,
        message: error instanceof Error ? error.message : 'Failed to establish Home session'
      }
      return 'error'
    }
  }

  inFlightAppOriginBootstrap = run().finally(() => {
    inFlightAppOriginBootstrap = null
  })
  return inFlightAppOriginBootstrap
}
