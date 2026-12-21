/**
 * Copyright (C) 2026 Nomidocloud
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import {
  NOMIDOCLOUD_SOURCE_REPOSITORY,
  resolveNomidocloudSourceUrl
} from '../../../src/helpers/nomidocloudSourceUrl'

describe('resolveNomidocloudSourceUrl', () => {
  it('links to the tagged tree for a release build id', () => {
    expect(resolveNomidocloudSourceUrl('1.1.0-0123456789ab')).toBe(
      `${NOMIDOCLOUD_SOURCE_REPOSITORY}/tree/v1.1.0`
    )
  })

  it.each([
    ['empty string', ''],
    ['dev build id', 'dev'],
    ['11 hex characters', '1.1.0-0123456789a'],
    ['prerelease version', '1.1.0-rc.1-0123456789ab'],
    ['path traversal attempt', '1.1.0/../x-0123456789ab']
  ])('falls back to the repository root for %s', (_label, buildId) => {
    expect(resolveNomidocloudSourceUrl(buildId)).toBe(NOMIDOCLOUD_SOURCE_REPOSITORY)
  })
})
