// API surface for Yuarcloud. Every call goes through the shared axios instance
// so the auth header and token-refresh interceptor are applied consistently.

import axios from 'axios'

// Ordinary API calls fail fast: 30 seconds is already long for JSON.
const API_TIMEOUT = 30000

// Transfers are a different question. A file that takes four minutes is not a
// hung request — it is a four-minute file — and the old shared 30s ceiling put
// a hard floor under the upload speed. Anything over 16 MB is sent in 10 MB
// chunks, so each piece had to finish inside 30s (about 2.7 Mbps) or the whole
// file failed with "timeout of 30000ms exceeded"; the simple path under that
// threshold needed ~1.1 Mbps for a 4 MB file. A phone hotspot, a busy uplink or
// a loaded Cloudflare tunnel all failed the same way, and the server's own 30s
// request deadline cut the request off independently.
//
// `0` disables the client deadline only for the calls that move bytes. The
// browser still reports a dropped connection, progress (bytes and rate) shows
// whether a transfer is alive, and the server's upload sessions have their own
// expiry for abandoned attempts. The final assembly call gets the same
// treatment: concatenating a multi-gigabyte file and hashing it is not a 30s
// operation even though its response body is small.
const TRANSFER_TIMEOUT = 0

// tus' bookkeeping calls are small JSON requests, not transfers, so they keep
// a deadline. Leaving them at the transfer timeout (none) meant a connection
// the tunnel quietly dropped could wedge the tray at 0% or 99% forever: the
// completion poll only checks its one-hour budget between polls, and it never
// gets there while a single request has not returned.
const TUS_CONTROL_TIMEOUT = 30000

const api = axios.create({
  baseURL: '/api',
  timeout: API_TIMEOUT,
  withCredentials: false,
})

// Read fresh on every call rather than caching: the refresh interceptor can
// rotate the access token at any time, and a preview URL built from a stale
// one would 401 the moment the media element asked for bytes.
const getToken = () => localStorage.getItem('access_token')

api.interceptors.request.use((config) => {
  const token = getToken()
  if (token) {
    config.headers.Authorization = `Bearer ${token}`
  }
  return config
})

// One refresh at a time, shared by everything that 401s while it runs.
//
// A drive screen fires several requests at once — the listing, the trash
// set, a preview token. When the access token has expired they all come back
// 401 at the same moment, and each one used to POST /auth/refresh
// independently. That is several near-identical round trips, several writes to
// localStorage racing each other, and — with server-side revocation in play —
// several chances for one of them to present a token another just replaced.
// Deduplicating makes it one.
let refreshInFlight = null

function refreshSession() {
  if (!refreshInFlight) {
    refreshInFlight = axios
      .post('/api/auth/refresh', { refresh_token: localStorage.getItem('refresh_token') })
      .then((response) => {
        const { access_token, refresh_token } = response.data.tokens
        localStorage.setItem('access_token', access_token)
        localStorage.setItem('refresh_token', refresh_token)
        return access_token
      })
      .finally(() => {
        refreshInFlight = null
      })
  }
  return refreshInFlight
}

api.interceptors.response.use(
  (response) => response,
  async (error) => {
    const original = error.config

    // A request that never reached the server — DNS failure, CORS rejection, an
    // aborted upload — has no config, and no response either. Reading
    // `original._retried` on it threw inside the interceptor, replacing the real
    // network error with "Cannot read properties of undefined". Every caller
    // then reported a generic message for something it could have described
    // exactly. Nothing below needs to run without a config, so bail first.
    if (!original) return Promise.reject(error)

    // Public share endpoints answer 401 to mean "this link needs a password".
    // That is not an expired session, so never redirect away from a share page.
    // DELETE /shares/:id is an owner action, not a public one: matching on the
    // path alone swallowed its expired-token 401, which then surfaced as a
    // failed delete instead of a silent refresh.
    const method = (original.method || 'get').toLowerCase()
    const isPublicShare =
      original.url?.startsWith('/shares/') && (method === 'get' || method === 'post')

    // A "sign in to upload" refusal is not an expired session. Refreshing it
    // would be pointless (there is no session) and clearing it could bounce a
    // visitor off the share page, so leave it to the caller to show the prompt.
    const loginRequired = error.response?.data?.login_required === true

    if (error.response?.status === 401 && !original._retried && !isPublicShare && !loginRequired) {
      original._retried = true
      const refreshToken = localStorage.getItem('refresh_token')

      if (refreshToken) {
        try {
          const accessToken = await refreshSession()
          original.headers = original.headers || {}
          original.headers.Authorization = `Bearer ${accessToken}`
          return api(original)
        } catch {
          // Refresh failed — the session is gone.
          clearSession()
        }
      } else {
        clearSession()
      }
    }

    return Promise.reject(error)
  }
)

function clearSession() {
  localStorage.removeItem('access_token')
  localStorage.removeItem('refresh_token')
  // A visitor on a public share link has no session to lose; leave them be.
  // The legacy /s/ prefix is still reachable via the redirect in App.jsx, so
  // both forms are spared or a visitor following an old link gets bounced.
  if (
    !location.pathname.startsWith('/login') &&
    !location.pathname.startsWith('/yc/') &&
    !location.pathname.startsWith('/s/')
  ) {
    location.href = '/login'
  }
}

/** Pull a human-readable message out of an axios error. */
export function apiError(error, fallback = 'Something went wrong') {
  // A timeout and an offline browser both arrive as an axios Error with no
  // response. Its `message` is accurate ("timeout of 30000ms exceeded",
  // "Network Error") but reads like a developer string in a toast, so name the
  // two cases the user can act on and keep the rest as the fallback.
  if (!error?.response) {
    if (error?.code === 'ECONNABORTED' || /timeout/i.test(error?.message || '')) {
      return 'The server took too long to respond.'
    }
    if (/network|failed to fetch/i.test(error?.message || '')) {
      return 'Could not reach the server.'
    }
  }
  return (
    error?.response?.data?.error ||
    error?.message ||
    fallback
  )
}

// ---------------------------------------------------------------------------
// Auth
// ---------------------------------------------------------------------------

export const authApi = {
  login: (username, password) => api.post('/auth/login', { username, password }),
  
  me: () => api.get('/auth/me'),
  changePassword: (data) => api.post('/auth/change-password', data),
  logout: () => api.post('/auth/logout'),
}

// ---------------------------------------------------------------------------
// Files
// ---------------------------------------------------------------------------

export const fileApi = {
  list: (params = {}) => api.get('/files', { params }),
  get: (id) => api.get(`/files/${id}`),
  createFolder: (data) => api.post('/files/folder', data),
  // Reports the byte count alongside the percentage. The percentage alone was
  // enough to draw the bar and not enough to answer "is this stuck?", which is
  // the question an upload panel invites.
  upload: (formData, onProgress, signal) =>
    api.post('/files/upload', formData, {
      timeout: TRANSFER_TIMEOUT,
      headers: { 'Content-Type': 'multipart/form-data' },
      signal,
      onUploadProgress: (e) => {
        if (onProgress && e.total) onProgress({ pct: Math.round((e.loaded * 100) / e.total), loaded: e.loaded })
      },
    }),
  remove: (id, permanent = false) => api.delete(`/files/${id}`, { params: { permanent } }),
  rename: (id, name) => api.patch(`/files/${id}/rename`, { name }),
  move: (id, data) => api.post(`/files/${id}/move`, data),
  copy: (id, data) => api.post(`/files/${id}/copy`, data),

  // Hands the browser a URL it can stream to disk. Minting the token is an
  // ordinary authenticated call, so it refreshes with everything else; the
  // token itself lives five minutes and only unlocks that one download.
  downloadToken: (id) => api.post(`/files/${id}/download-token`),
  batchDownloadToken: (ids) => api.post('/files/download-token', { ids }),

  downloadUrl: (id, token) =>
    `/api/files/${id}/download` + (token ? `?token=${encodeURIComponent(token)}` : ''),
  downloadZipUrl: (id, token) =>
    `/api/files/${id}/download-zip` + (token ? `?token=${encodeURIComponent(token)}` : ''),
  batchZipUrl: (token) =>
    '/api/files/download-zip' + (token ? `?token=${encodeURIComponent(token)}` : ''),

  // Asks for the short-lived token the viewer puts in a media URL. The session
  // access token never leaves a header — this one lives five minutes, is
  // pinned to this one file, and is rejected by every other endpoint.
  previewToken: (id) => api.post(`/files/${id}/preview-token`),

  // Ceilings the uploader has to respect. Read once and cached by upload.js:
  // the admin can change max_chunk_size or the parallel-upload count at
  // runtime, and a client that guessed its own values would start failing
  // uploads or run a different pool size as soon as it did.
  getUploadLimits: () => api.get('/files/upload-limits'),

  // Inline streaming URL for <img>/<video>/<audio>/<iframe>. Takes the file
  // record, not the id — PreviewModal hands one straight through.
  //
  // `width` is the ?w= hint the image viewer sends: it asks the server for a
  // screen-sized copy instead of the original, which is what stops a
  // multi-megabyte photo crossing a slow link in full. It is ignored for every
  // other kind, and a request without it is served the original.
  previewUrl: (item, previewToken, width) =>
    `/api/files/${item.id}/preview?token=${encodeURIComponent(previewToken || '')}` +
    (width ? `&w=${width}` : ''),

  // Same endpoint, but without the query token, for the previewers that parse
  // in the browser (text, xlsx, docx) and therefore fetch with a header anyway.
  previewBlobUrl: (item) => `/api/files/${item.id}/preview`,


  // Trash
  listTrash: () => api.get('/trash'),
  emptyTrash: () => api.post('/trash/empty'),
  trash: (id) => api.post(`/files/${id}/trash`),
  restore: (id) => api.post(`/files/${id}/restore`),
  deletePermanent: (id) => api.delete(`/files/${id}/permanent`),

  // Views
  search: (q, limit = 100) => api.get('/files/search', { params: { q, limit } }),
  shared: () => api.get('/files/shared'),
  stats: () => api.get('/files/stats'),
  folderTree: () => api.get('/files/folders/tree'),
  folderFlat: () => api.get('/files/folders/flat'),

  // Photo timeline. `filter` is "favorites" to show only starred files; the
  // server pages by offset and says whether a next page exists.
  photos: (params = {}) => api.get('/files/photos', { params }),
  memories: () => api.get('/files/photos/memories'),
  setFavorite: (id, favorite) => api.patch(`/files/${id}/favorite`, { favorite }),

  // Chunked upload
  initChunked: (data) => api.post('/files/upload/chunked/init', data),
  uploadChunk: (uploadId, index, blob, onProgress) => {
    const form = new FormData()
    form.append('chunk', blob, `chunk_${index}`)
    return api.post(`/files/upload/chunked/${uploadId}/chunk/${index}`, form, {
      timeout: TRANSFER_TIMEOUT,
      headers: { 'Content-Type': 'multipart/form-data' },
      onUploadProgress: (e) => {
        if (onProgress && e.total) onProgress({ pct: Math.round((e.loaded * 100) / e.total), loaded: e.loaded })
      },
    })
  },
  completeChunked: (uploadId) =>
    api.post(`/files/upload/chunked/${uploadId}/complete`, null, { timeout: TRANSFER_TIMEOUT }),
  chunkStatus: (uploadId) => api.get(`/files/upload/chunked/${uploadId}/status`),
  cancelChunked: (uploadId) => api.delete(`/files/upload/chunked/${uploadId}`),

  // tus 1.0: resumable uploads. PATCH carries raw bytes, not multipart, so the
  // body is sent through untouched and the protocol headers say where it goes.
  tusCreate: ({ size, metadata }) =>
    api.post('/files/tus', null, {
      timeout: TUS_CONTROL_TIMEOUT,
      headers: {
        'Tus-Resumable': '1.0.0',
        'Upload-Length': String(size),
        'Upload-Metadata': metadata,
      },
    }),
  tusHead: (uploadId) =>
    api.head(`/files/tus/${uploadId}`, {
      timeout: TUS_CONTROL_TIMEOUT,
      headers: { 'Tus-Resumable': '1.0.0' },
    }),
  tusPatch: (uploadId, offset, blob, onProgress, signal) =>
    api.patch(`/files/tus/${uploadId}`, blob, {
      timeout: TRANSFER_TIMEOUT,
      headers: {
        'Tus-Resumable': '1.0.0',
        'Upload-Offset': String(offset),
        'Content-Type': 'application/offset+octet-stream',
      },
      signal,
      // A Blob has to reach the network as bytes. Axios' default transform
      // would try to JSON-encode anything that is not a plain object.
      transformRequest: [(data) => data],
      onUploadProgress: (event) => {
        if (onProgress) onProgress(event.loaded || 0)
      },
    }),
  tusStatus: (uploadId) => api.get(`/files/tus/${uploadId}/status`, { timeout: TUS_CONTROL_TIMEOUT }),
  tusDelete: (uploadId) => api.delete(`/files/tus/${uploadId}`, { timeout: TUS_CONTROL_TIMEOUT }),
}

// ---------------------------------------------------------------------------
// Shares
// ---------------------------------------------------------------------------

export const shareApi = {
  create: (data) => api.post('/shares', data),
  // fileId narrows the list server-side; without it a user with many links
  // would silently miss the older ones past the page size.
  list: (fileId) => api.get('/shares', { params: fileId ? { file_id: fileId } : {} }),
  remove: (id) => api.delete(`/shares/${id}`),
  access: (token, password) => api.get(`/shares/${token}`, { params: { password } }),
  // Direct children of the shared folder, or of a folder inside it. Public:
  // the token in the path is the credential, same as download and preview.
  children: (token, password, path) =>
    api.get(`/shares/${token}/children`, { params: { password, path } }),
  // `path` selects a row inside a browsed folder; omitted, the shared item
  // itself is served.
  downloadUrl: (token, password, path) => {
    const query = new URLSearchParams({ password: password || '' })
    if (path) query.set('path', path)
    return `/api/shares/${token}/download?${query}`
  },
  // Inline streaming URL for the share page's viewer. Public: the share token
  // in the path is the credential, which is also how the download link works.
  // `width` carries the same ?w= hint as the signed-in URL.
  previewUrl: (token, password, path, width) => {
    const query = new URLSearchParams({ password: password || '' })
    if (path) query.set('path', path)
    if (width) query.set('w', String(width))
    return `/api/shares/${token}/preview?${query}`
  },
  // Public upload into a write-enabled shared folder.
  upload: (token, formData, password, onProgress, signal) =>
    api.post(`/shares/${token}/upload`, formData, {
      timeout: TRANSFER_TIMEOUT,
      headers: { 'Content-Type': 'multipart/form-data' },
      params: { password },
      signal,
      onUploadProgress: (e) => {
        if (onProgress && e.total) onProgress(Math.round((e.loaded * 100) / e.total))
      },
    }),

  // The visitor has no account, so the upload ceiling comes from a public
  // endpoint scoped to the link instead of /files/upload-limits.
  uploadLimits: (token, password) =>
    api.get(`/shares/${token}/upload-limits`, {
      timeout: TUS_CONTROL_TIMEOUT,
      params: { password },
    }),

  // tus 1.0 for visitors: the same resumable transport the signed-in page uses,
  // against the link-scoped base. The password rides in the query, like every
  // other public share call.
  tusCreate: (token, password, { size, metadata }) =>
    api.post(`/shares/${token}/tus`, null, {
      timeout: TUS_CONTROL_TIMEOUT,
      params: { password },
      headers: {
        'Tus-Resumable': '1.0.0',
        'Upload-Length': String(size),
        'Upload-Metadata': metadata,
      },
    }),
  tusHead: (token, password, uploadId) =>
    api.head(`/shares/${token}/tus/${uploadId}`, {
      timeout: TUS_CONTROL_TIMEOUT,
      params: { password },
      headers: { 'Tus-Resumable': '1.0.0' },
    }),
  tusPatch: (token, password, uploadId, offset, blob, onProgress, signal) =>
    api.patch(`/shares/${token}/tus/${uploadId}`, blob, {
      timeout: TRANSFER_TIMEOUT,
      params: { password },
      headers: {
        'Tus-Resumable': '1.0.0',
        'Upload-Offset': String(offset),
        'Content-Type': 'application/offset+octet-stream',
      },
      signal,
      // A Blob has to reach the network as bytes. Axios' default transform
      // would try to JSON-encode anything that is not a plain object.
      transformRequest: [(data) => data],
      onUploadProgress: (event) => {
        if (onProgress) onProgress(event.loaded || 0)
      },
    }),
  tusStatus: (token, password, uploadId) =>
    api.get(`/shares/${token}/tus/${uploadId}/status`, {
      timeout: TUS_CONTROL_TIMEOUT,
      params: { password },
    }),
  tusDelete: (token, password, uploadId) =>
    api.delete(`/shares/${token}/tus/${uploadId}`, {
      timeout: TUS_CONTROL_TIMEOUT,
      params: { password },
    }),
}

// ---------------------------------------------------------------------------
// Admin
// ---------------------------------------------------------------------------

export const adminApi = {
  getStats: () => api.get('/admin/stats'),
  getUsers: (params = {}) => api.get('/admin/users', { params }),
  getUser: (id) => api.get(`/admin/users/${id}`),
  createUser: (data) => api.post('/admin/users', data),
  updateUser: (id, data) => api.patch(`/admin/users/${id}`, data),
  deleteUser: (id) => api.delete(`/admin/users/${id}`),
  updateUserQuota: (id, quotaBytes) => api.patch(`/admin/users/${id}/quota`, { quota_bytes: quotaBytes }),
  updateUserRole: (id, role) => api.patch(`/admin/users/${id}/role`, { role }),
  // These take a plain object of query params. Passing a pre-built query string
  // throws "target must be an object" inside axios, which is how the audit tab
  // managed to render empty for so long — it only ever logged to the console.
  getAuditLogs: (params = {}) => api.get('/admin/audit-logs', { params }),
  getShares: (params = {}) => api.get('/admin/shares', { params }),
  deleteShare: (id) => api.delete(`/admin/shares/${id}`),
  getChunkedConfig: () => api.get('/admin/chunked-config'),
  updateChunkedConfig: (data) => api.post('/admin/chunked-config', data),
}

export default api
