import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('../../bindings/github.com/Aswanidev-vs/Miku/backend/auth/oauth2service', () => ({
  GetToken: vi.fn(),
}))

import * as OAuth2Service from '../../bindings/github.com/Aswanidev-vs/Miku/backend/auth/oauth2service'
import {
  clearAuthTokenCache,
  clearGqlCache,
  gqlMutate,
  gqlQuery,
  isAniListRateLimitError,
  isAniListTemporaryError,
} from './graphql'

const mockGetToken = vi.mocked(OAuth2Service.GetToken)

function response(value: unknown) {
  return new Response(JSON.stringify(value), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  })
}

beforeEach(() => {
  clearGqlCache()
  clearAuthTokenCache()
  mockGetToken.mockReset()
  mockGetToken.mockResolvedValue(null)
  vi.stubGlobal('fetch', vi.fn().mockImplementation(async () => response({ data: { value: 'fresh' } })))
})

describe('isAniListRateLimitError', () => {
  it.each([
    new Error('AniList rate limit exceeded (429). Please wait 12s and retry.'),
    'HTTP 429: Too Many Requests',
    'Request throttled by AniList',
  ])('recognizes %s', (error) => {
    expect(isAniListRateLimitError(error)).toBe(true)
  })

  it('does not classify ordinary GraphQL errors as rate limits', () => {
    expect(isAniListRateLimitError(new Error('Invalid token.'))).toBe(false)
    expect(isAniListRateLimitError(null)).toBe(false)
  })
})

describe('isAniListTemporaryError', () => {
  it('recognizes browser transport failures as recoverable', () => {
    expect(isAniListTemporaryError(new TypeError('Failed to fetch'))).toBe(true)
    expect(isAniListTemporaryError(new Error('AniList is temporarily unavailable.'))).toBe(true)
    expect(isAniListTemporaryError(new Error('The AniList API has been temporarily disabled.'))).toBe(true)
  })

  it('does not classify unrelated errors as temporary AniList failures', () => {
    expect(isAniListTemporaryError(new Error('Invalid token.'))).toBe(false)
  })
})

describe('GraphQL cache identity', () => {
  it('canonicalizes equivalent query formatting and variable key order', async () => {
    const fetchMock = vi.mocked(fetch)
    const variables = { filter: { b: 2, a: 1 }, page: 1 }

    await gqlQuery('query { Media(id: 1) { id } }', variables)
    await gqlQuery('query{ Media( id: 1 ){ id } }', { page: 1, filter: { a: 1, b: 2 } })

    expect(fetchMock).toHaveBeenCalledOnce()
  })

  it('does not share cached data between account scopes', async () => {
    const fetchMock = vi.mocked(fetch)
    mockGetToken
      .mockResolvedValueOnce({ access_token: 'account-a', token_type: 'Bearer', expires_at: 2_000_000_000 })
      .mockResolvedValueOnce({ access_token: 'account-b', token_type: 'Bearer', expires_at: 2_000_000_000 })

    await gqlQuery('query { Viewer { id } }')
    clearAuthTokenCache()
    await gqlQuery('query { Viewer { id } }')

    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(fetchMock.mock.calls[0][1]).not.toEqual(fetchMock.mock.calls[1][1])
  })

  it('treats different variables as different cache entries', async () => {
    const fetchMock = vi.mocked(fetch)

    await gqlQuery('query ($id: Int) { Media(id: $id) { id } }', { id: 1 })
    await gqlQuery('query ($id: Int) { Media(id: $id) { id } }', { id: 2 })

    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})

describe('GraphQL cache policy', () => {
  it('uses the media-detail TTL instead of the default TTL', async () => {
    vi.useFakeTimers()
    try {
      const fetchMock = vi.mocked(fetch)
      const query = 'query { Media(id: 7) { id } }'

      await gqlQuery(query)
      vi.advanceTimersByTime(5 * 60_000 - 1)
      await gqlQuery(query)
      expect(fetchMock).toHaveBeenCalledOnce()

      vi.advanceTimersByTime(1)
      await gqlQuery(query)
      expect(fetchMock).toHaveBeenCalledTimes(2)
    } finally {
      vi.useRealTimers()
    }
  })

  it('evicts the least recently used entry at the cache limit', async () => {
    const fetchMock = vi.mocked(fetch)

    for (let id = 0; id < 200; id++) {
      await gqlQuery('query ($id: Int) { Media(id: $id) { id } }', { id })
    }
    await gqlQuery('query ($id: Int) { Media(id: $id) { id } }', { id: 0 })
    await gqlQuery('query ($id: Int) { Media(id: $id) { id } }', { id: 200 })
    await gqlQuery('query ($id: Int) { Media(id: $id) { id } }', { id: 1 })

    expect(fetchMock).toHaveBeenCalledTimes(202)
  })
})

describe('GraphQL request deduplication', () => {
  it('shares one in-flight request between concurrent reads', async () => {
    const fetchMock = vi.mocked(fetch)
    let resolveRequest: ((value: Response) => void) | undefined
    fetchMock.mockImplementationOnce(() => new Promise((resolve) => {
      resolveRequest = resolve
    }))

    const first = gqlQuery('query { Media(id: 7) { id } }')
    const second = gqlQuery('query { Media(id: 7) { id } }')
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledOnce())

    resolveRequest?.(response({ data: { Media: { id: 7 } } }))
    await expect(Promise.all([first, second])).resolves.toEqual([
      { data: { Media: { id: 7 } } },
      { data: { Media: { id: 7 } } },
    ])
  })

  it('removes failed requests so a later read can retry', async () => {
    const fetchMock = vi.mocked(fetch)
    fetchMock
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(response({ data: { Media: { id: 7 } } }))

    await expect(gqlQuery('query { Media(id: 7) { id } }')).rejects.toThrow('temporarily unavailable')
    await expect(gqlQuery('query { Media(id: 7) { id } }')).resolves.toEqual({
      data: { Media: { id: 7 } },
    })
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})

describe('GraphQL mutation invalidation', () => {
  it('clears successful read results before the next query', async () => {
    const fetchMock = vi.mocked(fetch)
    const query = 'query { Media(id: 7) { id } }'

    await gqlQuery(query)
    await gqlMutate('mutation { SaveMediaListEntry(mediaId: 7, status: CURRENT) { id } }')
    await gqlQuery(query)

    expect(fetchMock).toHaveBeenCalledTimes(3)
  })

  it('keeps successful read results when a mutation fails', async () => {
    const fetchMock = vi.mocked(fetch)
    const query = 'query { Media(id: 7) { id } }'

    await gqlQuery(query)
    fetchMock.mockRejectedValueOnce(new TypeError('Failed to fetch'))

    await expect(gqlMutate('mutation { SaveMediaListEntry(mediaId: 7, status: CURRENT) { id } }'))
      .rejects.toThrow('temporarily unavailable')
    await gqlQuery(query)

    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})
