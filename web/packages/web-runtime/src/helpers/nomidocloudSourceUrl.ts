/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

export const NOMIDOCLOUD_SOURCE_REPOSITORY = 'https://github.com/volanddo/nomido-file-source'

const RELEASE_BUILD_ID_RE = /^(\d+\.\d+\.\d+)-[0-9a-f]{12}$/

/** Resolves the AGPL-3.0 corresponding-source URL for a given web build identifier. */
export function resolveNomidocloudSourceUrl(buildId: string): string {
  const match = RELEASE_BUILD_ID_RE.exec(buildId)
  if (!match) {
    return NOMIDOCLOUD_SOURCE_REPOSITORY
  }
  return `${NOMIDOCLOUD_SOURCE_REPOSITORY}/tree/v${match[1]}`
}
