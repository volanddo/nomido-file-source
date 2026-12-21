import { describe, test, expect, vi } from 'vitest'
import { mock } from 'vitest-mock-extended'
import { toNomidoMatch } from '../../../src/webdav/nomidocloudSearchProps'
import { SearchFactory } from '../../../src/webdav/search'
import { DavProperty } from '../../../src/webdav/constants'
import { DAV } from '../../../src/webdav/client'
import { WebDavOptions } from '../../../src/webdav/types'

describe('toNomidoMatch', () => {
  test('handles valid number counts and kinds', () => {
    expect(
      toNomidoMatch({ [DavProperty.NomidoMatchCount]: 5, [DavProperty.NomidoMatchKind]: 'keyword' })
    ).toEqual({
      nomidoMatchCount: 5,
      nomidoMatchKind: 'keyword'
    })
    expect(
      toNomidoMatch({ [DavProperty.NomidoMatchCount]: 0, [DavProperty.NomidoMatchKind]: 'meaning' })
    ).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: 'meaning'
    })
    expect(
      toNomidoMatch({ [DavProperty.NomidoMatchCount]: 10, [DavProperty.NomidoMatchKind]: 'both' })
    ).toEqual({
      nomidoMatchCount: 10,
      nomidoMatchKind: 'both'
    })
  })

  test('handles valid string counts', () => {
    expect(toNomidoMatch({ [DavProperty.NomidoMatchCount]: ' 7 ' })).toEqual({
      nomidoMatchCount: 7,
      nomidoMatchKind: ''
    })
  })

  test('handles missing or null props', () => {
    expect(toNomidoMatch(undefined)).toEqual({ nomidoMatchCount: 0, nomidoMatchKind: '' })
    expect(toNomidoMatch(null)).toEqual({ nomidoMatchCount: 0, nomidoMatchKind: '' })
    expect(toNomidoMatch({})).toEqual({ nomidoMatchCount: 0, nomidoMatchKind: '' })
  })

  test('rejects invalid count formats', () => {
    expect(toNomidoMatch({ [DavProperty.NomidoMatchCount]: 'abc' })).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
    expect(toNomidoMatch({ [DavProperty.NomidoMatchCount]: '-1' })).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
    expect(toNomidoMatch({ [DavProperty.NomidoMatchCount]: -1 })).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
    expect(toNomidoMatch({ [DavProperty.NomidoMatchCount]: '3.5' })).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
    expect(toNomidoMatch({ [DavProperty.NomidoMatchCount]: 3.5 })).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
    expect(toNomidoMatch({ [DavProperty.NomidoMatchCount]: '3abc' })).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
  })

  test('rejects invalid kinds', () => {
    expect(toNomidoMatch({ [DavProperty.NomidoMatchKind]: 'evil' })).toEqual({
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
  })
})

describe('SearchFactory.search', () => {
  test('maps nomidoMatchCount and nomidoMatchKind from dav.report results', async () => {
    const mockDav = {
      report: vi.fn().mockResolvedValue({
        range: '0-2/3',
        results: [
          {
            filename: '/spaces/space-1/doc1.txt',
            basename: 'doc1.txt',
            type: 'file',
            props: {
              [DavProperty.FileId]: 'file-1',
              [DavProperty.Highlights]: 'match',
              [DavProperty.NomidoMatchCount]: 4,
              [DavProperty.NomidoMatchKind]: 'keyword'
            }
          },
          {
            filename: '/spaces/space-1/doc2.txt',
            basename: 'doc2.txt',
            type: 'file',
            props: {
              [DavProperty.FileId]: 'file-2',
              [DavProperty.Highlights]: 'other',
              [DavProperty.NomidoMatchCount]: '2',
              [DavProperty.NomidoMatchKind]: 'meaning'
            }
          },
          {
            filename: '/spaces/space-1/doc3.txt',
            basename: 'doc3.txt',
            type: 'file',
            props: {
              [DavProperty.FileId]: 'file-3',
              [DavProperty.Highlights]: 'invalid',
              [DavProperty.NomidoMatchCount]: '3.5',
              [DavProperty.NomidoMatchKind]: 'evil'
            }
          }
        ]
      }),
      extraProps: []
    } as unknown as DAV

    const searcher = SearchFactory(mockDav, mock<WebDavOptions>())
    const res = await searcher.search('test', {})

    expect(res.resources).toHaveLength(3)
    expect(res.resources[0]).toMatchObject({
      id: 'file-1',
      highlights: 'match',
      nomidoMatchCount: 4,
      nomidoMatchKind: 'keyword'
    })
    expect(res.resources[1]).toMatchObject({
      id: 'file-2',
      highlights: 'other',
      nomidoMatchCount: 2,
      nomidoMatchKind: 'meaning'
    })
    expect(res.resources[2]).toMatchObject({
      id: 'file-3',
      highlights: 'invalid',
      nomidoMatchCount: 0,
      nomidoMatchKind: ''
    })
  })
})
