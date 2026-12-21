/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import type { AxiosInstance, InternalAxiosRequestConfig } from 'axios'
import { DAV_CLIENT_OUTDATED_EVENT } from '@opencloud-eu/web-client/webdav'
import {
  WEB_VERSION_HEADER,
  handleVersionOutdatedResponse,
  withWebVersionHeader
} from '../services/nomidocloudVersionCheck'

const ABSOLUTE_URL = /^(?:[a-z][a-z0-9+.-]*:|\/\/)/i

function resolveTargetUrl(
  config: Pick<InternalAxiosRequestConfig, 'url' | 'baseURL'>
): string | undefined {
  const url = config.url?.trim()
  const baseURL = config.baseURL?.trim()
  if (url && ABSOLUTE_URL.test(url)) {
    return url
  }
  if (baseURL && ABSOLUTE_URL.test(baseURL)) {
    try {
      return new URL(url || '', baseURL.startsWith('//') ? `https:${baseURL}` : baseURL).toString()
    } catch {
      return url || baseURL
    }
  }
  return url || baseURL
}

/** Attaches `X-Nomido-Web-Version` to eligible requests and handles `426 CLIENT_OUTDATED` responses. */
export function attachNomidoVersionInterceptors(instance: AxiosInstance): void {
  instance.interceptors.request.use((config) => {
    const version = withWebVersionHeader({}, resolveTargetUrl(config))[WEB_VERSION_HEADER]
    if (version) {
      config.headers.set(WEB_VERSION_HEADER, version)
    }
    return config
  })

  instance.interceptors.response.use(
    (response) => response,
    (error) => {
      if (error?.response?.status === 426) {
        void handleVersionOutdatedResponse(error.response.status, error.response.data).catch(
          (): void => undefined
        )
      }
      return Promise.reject(error)
    }
  )
}

let davOutdatedListenerRegistered = false

/** Routes WebDAV client `426` events (dispatched by the DAV client) to the version check. */
export function registerDavVersionOutdatedListener(): void {
  if (davOutdatedListenerRegistered || typeof window === 'undefined') {
    return
  }
  davOutdatedListenerRegistered = true
  window.addEventListener(DAV_CLIENT_OUTDATED_EVENT, (event: Event) => {
    const detail = (event as CustomEvent<{ status?: number; body?: unknown }>).detail
    if (detail?.status === 426) {
      void handleVersionOutdatedResponse(detail.status, detail.body).catch((): void => undefined)
    }
  })
}
