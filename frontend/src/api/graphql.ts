// Lazy-loaded Wails binding — avoids crash if runtime isn't ready at module load time
let OAuth2Service: any = null
let authLoaded = false

async function ensureAuth() {
  if (authLoaded) return
  try {
    OAuth2Service = await import('../../bindings/github.com/Aswanidev-vs/Miku/backend/auth/oauth2service')
  } catch (e) {
    console.warn('[Miku GraphQL] OAuth2 bindings not available:', e)
  }
  authLoaded = true
}

const ANILIST_GRAPHQL_URL = 'https://graphql.anilist.co'

interface GraphQLResponse {
  data?: any
  errors?: Array<{ message: string }>
}

interface AuthContext {
  headers: Record<string, string>
  accountScope: string
}

/** Returns true when AniList has temporarily throttled the request. */
export function isAniListRateLimitError(error: unknown): boolean {
  const message = error instanceof Error
    ? error.message
    : typeof error === 'string'
      ? error
      : (error as { message?: unknown } | null)?.message

  return typeof message === 'string' && /\b429\b|rate[\s-]?limit|too many requests|throttl/i.test(message)
}

/** Returns true for throttling and short-lived transport failures from AniList. */
export function isAniListTemporaryError(error: unknown): boolean {
  const message = error instanceof Error
    ? error.message
    : typeof error === 'string'
      ? error
      : (error as { message?: unknown } | null)?.message

  return isAniListRateLimitError(error) || (
    typeof message === 'string' && /\b403\b|\b5\d{2}\b|failed to fetch|network error|networkerror|temporarily unavailable|temporarily disabled|service unavailable|severe stability/i.test(message)
  )
}

// ---- In-memory cache (avoids re-fetching on tab switch without persisting private data) ----
interface CacheEntry {
  ts: number
  ttl: number
  data: GraphQLResponse
}

const cache = new Map<string, CacheEntry>()
const inFlight = new Map<string, Promise<GraphQLResponse>>()
const CACHE_TTLS = {
  search: 45_000,
  media: 5 * 60_000,
  activity: 30_000,
  profile: 2 * 60_000,
  default: 20_000,
} as const
const MAX_CACHE_ENTRIES = 200
let cacheGeneration = 0

function canonicalizeQuery(query: string): string {
  const tokens: string[] = []
  let index = 0

  while (index < query.length) {
    const char = query[index]
    if (/\s|,/.test(char)) {
      index++
      continue
    }
    if (char === '#') {
      while (index < query.length && query[index] !== '\n' && query[index] !== '\r') index++
      continue
    }
    if (query.startsWith('...', index)) {
      tokens.push('...')
      index += 3
      continue
    }
    if (query.startsWith('"""', index)) {
      const end = query.indexOf('"""', index + 3)
      const next = end === -1 ? query.length : end + 3
      tokens.push(query.slice(index, next))
      index = next
      continue
    }
    if (char === '"') {
      let end = index + 1
      let escaped = false
      while (end < query.length) {
        const current = query[end]
        if (!escaped && current === '"') {
          end++
          break
        }
        escaped = !escaped && current === '\\'
        if (current !== '\\') escaped = false
        end++
      }
      tokens.push(query.slice(index, end))
      index = end
      continue
    }
    const name = query.slice(index).match(/^[A-Za-z_][A-Za-z0-9_]*/)
    if (name) {
      tokens.push(name[0])
      index += name[0].length
      continue
    }
    const number = query.slice(index).match(/^-?(?:\d+\.\d+|\d+)(?:[eE][+-]?\d+)?/)
    if (number) {
      tokens.push(number[0])
      index += number[0].length
      continue
    }
    tokens.push(char)
    index++
  }

  return tokens.join(' ')
}

function stableSerialize(value: unknown): string {
  if (value === null || typeof value !== 'object') {
    return value === undefined ? 'null' : JSON.stringify(value)
  }
  if (Array.isArray(value)) {
    return `[${value.map((item) => stableSerialize(item)).join(',')}]`
  }
  const object = value as Record<string, unknown>
  return `{${Object.keys(object)
    .filter((key) => object[key] !== undefined)
    .sort()
    .map((key) => `${JSON.stringify(key)}:${stableSerialize(object[key])}`)
    .join(',')}}`
}

function cacheKey(query: string, variables: Record<string, any> | undefined, accountScope: string): string {
  return `${accountScope}|${canonicalizeQuery(query)}|${stableSerialize(variables ?? {})}`
}

function cacheTtl(query: string): number {
  const normalized = query.toLowerCase()
  if (normalized.includes('search:') || normalized.includes('search(')) return CACHE_TTLS.search
  if (normalized.includes('activity') || normalized.includes('medialist')) return CACHE_TTLS.activity
  if (normalized.includes('viewer') || /\buser\s*\(/.test(normalized)) return CACHE_TTLS.profile
  if (/\bmedia\s*\(/.test(normalized)) return CACHE_TTLS.media
  return CACHE_TTLS.default
}

function isMutation(query: string): boolean {
  return /^\s*mutation\b/i.test(query)
}

function getCache(key: string): GraphQLResponse | null {
  const entry = cache.get(key)
  if (entry && Date.now() - entry.ts < entry.ttl) {
    cache.delete(key)
    cache.set(key, entry)
    return entry.data
  }
  if (entry) cache.delete(key)
  return null
}

function setCache(key: string, data: GraphQLResponse, ttl: number) {
  cache.delete(key)
  while (cache.size >= MAX_CACHE_ENTRIES) {
    const oldest = cache.keys().next().value
    if (oldest === undefined) break
    cache.delete(oldest)
  }
  cache.set(key, { ts: Date.now(), ttl, data })
}

/** Clear cache (e.g. on logout) */
export function clearGqlCache() {
  cache.clear()
  inFlight.clear()
  cacheGeneration++
}

export function clearAuthTokenCache() {
  cachedToken = null
  cachedAccountScope = null
  tokenPromise = null
  authContextGeneration++
}

// ---- Auth header (cached per-session to avoid repeated backend calls) ----
let cachedToken: string | null = null
let cachedAccountScope: string | null = null
let tokenPromise: Promise<AuthContext> | null = null
let authContextGeneration = 0

async function fingerprintToken(token: string): Promise<string> {
  try {
    if (globalThis.crypto?.subtle && typeof TextEncoder !== 'undefined') {
      const bytes = new TextEncoder().encode(token)
      const digest = await globalThis.crypto.subtle.digest('SHA-256', bytes)
      return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('')
    }
  } catch {
    // Fall through to a non-sensitive deterministic fingerprint.
  }

  let hash = 2166136261
  for (let index = 0; index < token.length; index++) {
    hash ^= token.charCodeAt(index)
    hash = Math.imul(hash, 16777619)
  }
  return `fallback-${(hash >>> 0).toString(16)}`
}

async function getAuthContext(): Promise<AuthContext> {
  await ensureAuth()
  if (!OAuth2Service) return { headers: {}, accountScope: 'anonymous' }
  if (cachedToken && cachedAccountScope) {
    return { headers: { Authorization: `Bearer ${cachedToken}` }, accountScope: cachedAccountScope }
  }

  // Debounce rapid token lookups (multiple parallel queries at page load)
  if (!tokenPromise) {
    const generation = authContextGeneration
    const request = OAuth2Service.GetToken()
      .then(async (t) => {
        const token = t?.access_token ?? null
        if (!token || generation !== authContextGeneration) {
          return { headers: {}, accountScope: 'anonymous' }
        }
        cachedToken = token
        cachedAccountScope = await fingerprintToken(token)
        return { headers: { Authorization: `Bearer ${token}` }, accountScope: cachedAccountScope }
      })
      .catch(() => {
        cachedToken = null
        cachedAccountScope = null
        return { headers: {}, accountScope: 'anonymous' }
      })
    const pending = request.finally(() => {
      if (tokenPromise === pending) tokenPromise = null
    })
    tokenPromise = pending
  }

  return tokenPromise!
}

// ---- Core query function ----
export async function gqlQuery(query: string, variables?: Record<string, any>): Promise<GraphQLResponse> {
  const authContext = await getAuthContext()
  const key = cacheKey(query, variables, authContext.accountScope)
  const mutation = isMutation(query)

  // Check cache (only for non-mutation queries)
  if (!mutation) {
    const cached = getCache(key)
    if (cached) return cached

    const pending = inFlight.get(key)
    if (pending) return pending
  }

  const requestGeneration = cacheGeneration
  const request = (async () => {
    let response: Response
    try {
      response = await fetch(ANILIST_GRAPHQL_URL, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Accept': 'application/json',
          ...authContext.headers,
        },
        body: JSON.stringify({ query, variables }),
      })
    } catch {
      throw new Error('AniList is temporarily unavailable. Please check your connection and try again.')
    }

    if (response.status === 429) {
      const retryAfter = response.headers.get('Retry-After')
      const waitMsg = retryAfter ? `Please wait ${retryAfter}s and retry.` : 'Please wait a moment before trying again.'
      throw new Error(`AniList rate limit exceeded (429). ${waitMsg}`)
    }

    if (!response.ok) {
      let errMsg = `Request failed (${response.status})`
      try {
        const errJson = await response.json()
        if (errJson?.errors?.[0]?.message) {
          errMsg = errJson.errors[0].message
        }
      } catch {
        // Non-JSON response (e.g. Cloudflare / 502 / 504)
      }
      throw new Error(errMsg)
    }

    const json = await response.json()

    if (json.errors?.length) {
      throw new Error(json.errors[0].message)
    }

    if (!mutation && requestGeneration === cacheGeneration) {
      setCache(key, json, cacheTtl(query))
    }

    return json
  })()

  if (!mutation) {
    inFlight.set(key, request)
    try {
      return await request
    } finally {
      if (inFlight.get(key) === request) inFlight.delete(key)
    }
  }

  return request
}

/**
 * Execute a mutation and invalidate read caches only after it succeeds.
 * The generation guard in gqlQuery prevents an older in-flight read from
 * repopulating the cache after this invalidation.
 */
export async function gqlMutate(query: string, variables?: Record<string, any>): Promise<GraphQLResponse> {
  const response = await gqlQuery(query, variables)
  clearGqlCache()
  return response
}
