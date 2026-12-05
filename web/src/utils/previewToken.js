/**
 * Short-lived preview tokens, shared by the full-screen viewer and the
 * thumbnails drawn in every listing.
 *
 * A media element needs the token in its URL, and the session token must not
 * travel there. Minting one per file is cheap, but a folder of photos would
 * ask for a token for each thumbnail and then ask again when one is opened —
 * so a token is remembered for the file it was minted for and reused by every
 * caller until it nears expiry.
 */
import { fileApi } from './api'

// A preview token is good for five minutes. Holding on to it for that window is
// what makes a reopen instant: the URL is unchanged, so the browser can answer
// from its cache instead of downloading the original again. The safety margin
// stops a token being used right up to the edge, where a slow request would
// turn into a 401.
const PREVIEW_TOKEN_TTL_MS = 5 * 60 * 1000
const PREVIEW_TOKEN_SAFETY_MS = 45 * 1000

const cache = new Map()
const inflight = new Map()

export function cachedPreviewToken(fileId) {
  if (!fileId) return null
  const entry = cache.get(fileId)
  if (!entry) return null
  if (entry.expiresAt - Date.now() <= PREVIEW_TOKEN_SAFETY_MS) {
    cache.delete(fileId)
    return null
  }
  return entry.token
}

export function rememberPreviewToken(fileId, token, expiresIn) {
  const seconds = Number(expiresIn)
  const ttl = Number.isFinite(seconds) && seconds > 0 ? seconds * 1000 : PREVIEW_TOKEN_TTL_MS
  cache.set(fileId, { token, expiresAt: Date.now() + ttl })
}

/**
 * The cached token if there is one, otherwise a request every caller asking for
 * the same file while it is in flight shares.
 */
export function ensurePreviewToken(fileId) {
  const cached = cachedPreviewToken(fileId)
  if (cached) return Promise.resolve(cached)
  const pending = inflight.get(fileId)
  if (pending) return pending
  const request = fileApi.previewToken(fileId)
    .then((res) => {
      const token = res.data?.token
      if (token) rememberPreviewToken(fileId, token, res.data?.expires_in)
      return token || null
    })
    .finally(() => { inflight.delete(fileId) })
  inflight.set(fileId, request)
  return request
}

// Fetch a token before its file is opened. Failures are silent: this is only an
// optimisation, and the real request will surface any error.
export function warmPreviewToken(fileId) {
  if (!fileId || cachedPreviewToken(fileId)) return
  ensurePreviewToken(fileId).catch(() => {})
}
