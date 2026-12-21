import { DavProperty } from './constants/dav'
import { NomidoMatchKind } from '../helpers/resource/types'

export function toNomidoMatch(props: Record<string, unknown> | undefined | null): {
  nomidoMatchCount: number
  nomidoMatchKind: NomidoMatchKind
} {
  let nomidoMatchCount = 0
  if (props) {
    const rawCount = props[DavProperty.NomidoMatchCount]
    if (typeof rawCount === 'number') {
      if (Number.isInteger(rawCount) && Number.isSafeInteger(rawCount) && rawCount >= 0) {
        nomidoMatchCount = rawCount
      }
    } else if (typeof rawCount === 'string') {
      const trimmed = rawCount.trim()
      if (/^\d+$/.test(trimmed)) {
        const parsed = Number.parseInt(trimmed, 10)
        if (Number.isSafeInteger(parsed)) {
          nomidoMatchCount = parsed
        }
      }
    }
  }

  let nomidoMatchKind: NomidoMatchKind = ''
  if (props) {
    const rawKind = props[DavProperty.NomidoMatchKind]
    if (rawKind === 'keyword' || rawKind === 'meaning' || rawKind === 'both') {
      nomidoMatchKind = rawKind
    }
  }

  return {
    nomidoMatchCount,
    nomidoMatchKind
  }
}
