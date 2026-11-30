import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'

vi.mock('@wailsio/runtime', () => ({
  Browser: { OpenURL: vi.fn() },
}))

vi.mock('../../bindings/github.com/Aswanidev-vs/Miku/backend/auth/oauth2service', () => ({
  StartCallbackServer: vi.fn(),
  GetAuthorizationURL: vi.fn(),
  GetToken: vi.fn(),
  HandleCallback: vi.fn(),
  ConsumePendingCode: vi.fn(),
  Logout: vi.fn(),
  IsAuthenticated: vi.fn(),
  GetPendingCode: vi.fn(),
}))

vi.mock('../api/graphql', () => ({
  clearGqlCache: vi.fn(),
  clearAuthTokenCache: vi.fn(),
  isAniListTemporaryError: (error: unknown) =>
    error instanceof Error && /failed to fetch|temporarily unavailable|temporarily disabled/i.test(error.message),
}))

import * as OAuth2Service from '../../bindings/github.com/Aswanidev-vs/Miku/backend/auth/oauth2service'
import { useAuthStore } from './auth'

describe('auth store', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
    vi.useFakeTimers()
    vi.stubGlobal('fetch', vi.fn())
  })

  afterEach(() => {
    vi.clearAllTimers()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('keeps the local session authenticated when AniList is temporarily unavailable', async () => {
    const authStore = useAuthStore()
    authStore.isAuthenticated = true
    vi.mocked(OAuth2Service.GetToken).mockResolvedValue({
      access_token: 'access-token',
      refresh_token: '',
      token_type: 'Bearer',
      expires_at: 2_000_000_000,
    })
    vi.mocked(fetch).mockRejectedValue(new TypeError('Failed to fetch'))

    await authStore.fetchUser()

    expect(authStore.isLoggedIn).toBe(true)
    expect(authStore.currentUser).toBeNull()
    expect(authStore.error).toBe('AniList is temporarily unavailable. Please try again later.')
  })

  it('does not present a maintenance response as a missing account', async () => {
    const authStore = useAuthStore()
    vi.mocked(OAuth2Service.IsAuthenticated).mockResolvedValue(true)
    vi.mocked(OAuth2Service.GetToken).mockResolvedValue({
      access_token: 'access-token',
      refresh_token: '',
      token_type: 'Bearer',
      expires_at: 2_000_000_000,
    })
    vi.mocked(fetch).mockResolvedValue(new Response(
      JSON.stringify({ errors: [{ message: 'The AniList API has been temporarily disabled.' }] }),
      { status: 403, headers: { 'Content-Type': 'application/json' } },
    ))

    await authStore.checkAuth()

    expect(authStore.isLoggedIn).toBe(true)
    expect(authStore.currentUser).toBeNull()
    expect(authStore.error).toBe('AniList is temporarily unavailable. Please try again later.')
  })

  it('retries the profile request and recovers without another login', async () => {
    const authStore = useAuthStore()
    authStore.isAuthenticated = true
    vi.mocked(OAuth2Service.GetToken).mockResolvedValue({
      access_token: 'access-token',
      refresh_token: '',
      token_type: 'Bearer',
      expires_at: 2_000_000_000,
    })
    vi.mocked(fetch)
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(new Response(
        JSON.stringify({ data: { Viewer: { id: 42, name: 'Recovered user' } } }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ))

    await authStore.fetchUser()
    expect(authStore.isLoggedIn).toBe(true)
    expect(authStore.currentUser).toBeNull()
    expect(fetch).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(30_000)

    expect(fetch).toHaveBeenCalledTimes(2)
    expect(authStore.isLoggedIn).toBe(true)
    expect(authStore.currentUser).toEqual({ id: 42, name: 'Recovered user' })
    expect(authStore.error).toBeNull()
  })

  it('cancels a pending profile retry when the user logs out', async () => {
    const authStore = useAuthStore()
    authStore.isAuthenticated = true
    vi.mocked(OAuth2Service.GetToken).mockResolvedValue({
      access_token: 'access-token',
      refresh_token: '',
      token_type: 'Bearer',
      expires_at: 2_000_000_000,
    })
    vi.mocked(fetch).mockRejectedValue(new TypeError('Failed to fetch'))

    await authStore.fetchUser()
    await authStore.logout()
    await vi.advanceTimersByTimeAsync(30_000)

    expect(fetch).toHaveBeenCalledTimes(1)
    expect(authStore.isLoggedIn).toBe(false)
  })
})
