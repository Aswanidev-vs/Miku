import { defineStore } from 'pinia'
import { ref, computed, onScopeDispose } from 'vue'
import { Browser } from '@wailsio/runtime'
import * as OAuth2Service from '../../bindings/github.com/Aswanidev-vs/Miku/backend/auth/oauth2service'
import { clearAuthTokenCache, clearGqlCache, isAniListTemporaryError } from '../api/graphql'
import type { User } from '../types'

export const useAuthStore = defineStore('auth', () => {
  const user = ref<User | null>(null)
  const isAuthenticated = ref(false)
  const loading = ref(false)
  const error = ref<string | null>(null)
  const showCallbackInput = ref(false)
  const authFlowInProgress = ref(false)

  const currentUser = computed(() => user.value)
  const isLoggedIn = computed(() => isAuthenticated.value)

  let callbackInFlight: Promise<void> | null = null
  let lastCallbackValue = ''
  let lastCallbackAt = 0
  let profileRetryTimer: ReturnType<typeof setTimeout> | null = null
  let profileRetryAttempt = 0
  let profileFetchInFlight: Promise<void> | null = null
  let authGeneration = 0

  const profileRetryDelays = [30_000, 90_000, 300_000]

  function clearProfileRetry() {
    if (profileRetryTimer !== null) {
      clearTimeout(profileRetryTimer)
      profileRetryTimer = null
    }
    profileRetryAttempt = 0
  }

  function cancelProfileRetryTimer() {
    if (profileRetryTimer !== null) {
      clearTimeout(profileRetryTimer)
      profileRetryTimer = null
    }
  }

  function scheduleProfileRetry(retryAfterMs?: number) {
    if (!isAuthenticated.value || profileRetryTimer !== null) return

    const delayIndex = Math.min(profileRetryAttempt, profileRetryDelays.length - 1)
    const delay = retryAfterMs ?? profileRetryDelays[delayIndex]
    profileRetryAttempt = delayIndex + 1
    profileRetryTimer = setTimeout(() => {
      profileRetryTimer = null
      if (!isAuthenticated.value) {
        profileRetryAttempt = 0
        return
      }
      void fetchUser({ background: true })
    }, delay)
  }

  function parseRetryAfter(value: string | null): number | undefined {
    if (!value) return undefined

    const seconds = Number(value)
    if (Number.isFinite(seconds) && seconds >= 0) return Math.max(1_000, seconds * 1_000)

    const retryAt = Date.parse(value)
    if (!Number.isNaN(retryAt)) return Math.max(1_000, retryAt - Date.now())

    return undefined
  }

  function handleOnline() {
    if (!isAuthenticated.value || (profileRetryTimer === null && profileFetchInFlight === null)) return

    // Keep the backoff attempt, but do not wait for a timer after connectivity returns.
    cancelProfileRetryTimer()
    void fetchUser({ background: true })
  }

  function isAniListAuthenticationFailure(value: unknown): boolean {
    const message = value instanceof Error ? value.message : String(value ?? '')
    return /\b401\b|invalid token|unauthori[sz]ed|authentication (?:failed|required|expired)/i.test(message)
  }

  if (typeof window !== 'undefined') {
    window.addEventListener('online', handleOnline)
    onScopeDispose(() => window.removeEventListener('online', handleOnline))
  }

  async function login() {
    loading.value = true
    authFlowInProgress.value = true
    error.value = null
    try {
      // Register DOM event listener as backup for Android Chrome Custom Tab deep link
      // Java's handleDeepLink dispatches 'oauth-callback' CustomEvent via window
      const domHandler = (e: Event) => {
        const detail = (e as CustomEvent).detail
        if (detail) {
          console.log('[Miku Auth] DOM oauth-callback received, length:', detail.length)
          handleCallback(detail).catch(() => {})
        }
        window.removeEventListener('oauth-callback', domHandler)
      }
      window.addEventListener('oauth-callback', domHandler)

      // Start localhost callback server before generating the URL
      await OAuth2Service.StartCallbackServer()

      const url = await OAuth2Service.GetAuthorizationURL()

      if (!url || !url.includes('client_id=')) {
        throw new Error('Failed to generate authorization URL. Please check that ANILIST_CLIENT_ID is configured.')
      }

      // Open URL via Wails runtime (opens system browser / Chrome Custom Tab on Android)
      try {
        await Browser.OpenURL(url)
      } catch {
        // Fallback for desktop if OpenURL fails
        window.open(url, '_blank')
      }

      // Clean up DOM listener after 120s if it never fires
      setTimeout(() => window.removeEventListener('oauth-callback', domHandler), 120_000)
    } catch (e) {
      authFlowInProgress.value = false
      const errorMessage = e instanceof Error ? e.message : 'Login failed'
      error.value = errorMessage
      console.error('Login error:', errorMessage)
    } finally {
      loading.value = false
    }
  }

  async function handleCallback(tokenOrCode: string) {
    const now = Date.now()
    if (callbackInFlight) return callbackInFlight
    if (tokenOrCode === lastCallbackValue && now - lastCallbackAt < 15_000) return
    lastCallbackValue = tokenOrCode
    lastCallbackAt = now

    callbackInFlight = doHandleCallback(tokenOrCode)
    try {
      await callbackInFlight
    } finally {
      callbackInFlight = null
    }
  }

  async function doHandleCallback(tokenOrCode: string) {
    loading.value = true
    error.value = null
    try {
      // Always exchange the authorization code for a token via the backend.
      // AniList auth codes can be hundreds of chars, so length-based heuristics fail.
      await OAuth2Service.HandleCallback(tokenOrCode)
      // Clear the pending code after successful exchange so it can't be reused
      await OAuth2Service.ConsumePendingCode()
      clearAuthTokenCache()
      clearGqlCache()
      isAuthenticated.value = true
      authGeneration += 1
      profileFetchInFlight = null
      showCallbackInput.value = false
      await fetchUser()
      authFlowInProgress.value = false
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Authentication failed'
      console.error('[Miku] handleCallback error:', msg)
      error.value = msg
      authFlowInProgress.value = false
    } finally {
      loading.value = false
    }
  }

  async function fetchUser(options: { background?: boolean } = {}) {
    if (!options.background) clearProfileRetry()
    if (profileFetchInFlight) return profileFetchInFlight
    const requestGeneration = authGeneration

    const request = (async () => {
      if (!options.background) {
        loading.value = true
        error.value = null
      }

      let retryAfterMs: number | undefined

      try {
      // NOTE: GraphQLClient is not bound as a Wails service.
      // For now, use the AniList GraphQL API directly from frontend via fetch.
      const token = await OAuth2Service.GetToken()
      if (!token) {
        throw new Error('No auth token available')
      }

      const query = `
        query {
          Viewer {
            id
            name
            about(asHtml: false)
            avatar {
              large
              medium
            }
            bannerImage
            options {
              titleLanguage
              displayAdultContent
            }
            mediaListOptions {
              scoreFormat
              animeList {
                customLists
                sectionOrder
              }
              mangaList {
                customLists
                sectionOrder
              }
            }
            statistics {
              anime {
                count
                meanScore
                minutesWatched
                episodesWatched
                genres(limit: 8, sort: COUNT_DESC) {
                  genre
                  count
                }
                tags(limit: 8, sort: COUNT_DESC) {
                  tag {
                    name
                  }
                  count
                }
                studios(limit: 8, sort: COUNT_DESC) {
                  studio {
                    name
                  }
                  count
                }
                staff(limit: 8, sort: COUNT_DESC) {
                  staff {
                    name {
                      full
                    }
                  }
                  count
                }
                voiceActors(limit: 8, sort: COUNT_DESC) {
                  voiceActor {
                    name {
                      full
                    }
                  }
                  count
                }
              }
              manga {
                count
                meanScore
                chaptersRead
                volumesRead
                genres(limit: 8, sort: COUNT_DESC) {
                  genre
                  count
                }
                tags(limit: 8, sort: COUNT_DESC) {
                  tag {
                    name
                  }
                  count
                }
              }
            }
          }
        }
      `

      const response = await fetch('https://graphql.anilist.co', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Accept': 'application/json',
          'Authorization': `Bearer ${token.access_token}`,
        },
        body: JSON.stringify({ query }),
      })

      let data: {
        data?: { Viewer?: User }
        errors?: Array<{ message?: string }>
      }
      try {
        data = await response.json()
      } catch {
        throw new Error(`AniList returned an invalid response (${response.status}).`)
      }

      if (!response.ok) {
        if (response.status === 429) {
          retryAfterMs = parseRetryAfter(response.headers.get('Retry-After'))
        }
        throw new Error(data?.errors?.[0]?.message || `AniList request failed (${response.status}).`)
      }

      if (data?.errors?.length) {
        throw new Error(data.errors[0].message)
      }

      if (data?.data?.Viewer) {
        if (requestGeneration !== authGeneration) return
        user.value = data.data.Viewer
        error.value = null
        profileRetryAttempt = 0
      } else {
        throw new Error('AniList did not return the signed-in profile.')
      }
      } catch (e) {
        if (requestGeneration !== authGeneration) return
        const message = e instanceof Error ? e.message : 'Failed to fetch user'
        if (isAniListAuthenticationFailure(e)) {
          authGeneration += 1
          clearProfileRetry()
          try {
            await OAuth2Service.Logout()
          } catch {
            // The local state still must stop presenting an invalid token as active.
          }
          clearAuthTokenCache()
          clearGqlCache()
          user.value = null
          isAuthenticated.value = false
          error.value = 'AniList session expired. Please sign in again.'
        } else if (isAniListTemporaryError(e) || /\b5\d{2}\b/.test(message)) {
          error.value = 'AniList is temporarily unavailable. Please try again later.'
          scheduleProfileRetry(retryAfterMs)
        } else {
          error.value = message
        }
      } finally {
        if (!options.background) loading.value = false
      }
    })()

    profileFetchInFlight = request
    try {
      await request
    } finally {
      if (profileFetchInFlight === request) profileFetchInFlight = null
    }
  }

  async function logout() {
    authGeneration += 1
    clearProfileRetry()
    profileFetchInFlight = null
    loading.value = true
    error.value = null
    try {
      await OAuth2Service.Logout()
      clearAuthTokenCache()
      clearGqlCache()
      lastCallbackValue = ''
      lastCallbackAt = 0
      user.value = null
      isAuthenticated.value = false
      authFlowInProgress.value = false
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Logout failed'
    } finally {
      loading.value = false
    }
  }

  async function checkAuth() {
    loading.value = true
    error.value = null
    try {
      const authenticated = await OAuth2Service.IsAuthenticated()
      isAuthenticated.value = authenticated
      if (authenticated) {
        await fetchUser()
      } else {
        authGeneration += 1
        clearProfileRetry()
        profileFetchInFlight = null
        clearAuthTokenCache()
        clearGqlCache()
        user.value = null
      }
    } catch (e) {
      clearProfileRetry()
      error.value = e instanceof Error ? e.message : 'Auth check failed'
      isAuthenticated.value = false
      authFlowInProgress.value = false
    } finally {
      loading.value = false
    }
  }

  return {
    user,
    isAuthenticated,
    loading,
    error,
    authFlowInProgress,
    currentUser,
    isLoggedIn,
    showCallbackInput,
    login,
    handleCallback,
    fetchUser,
    logout,
    checkAuth,
  }
})
