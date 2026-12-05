/**
 * Upload for a public share link.
 *
 * A small file still goes in one multipart POST; anything larger runs the same
 * tus 1.0 loop the signed-in page uses, against the share-scoped routes. That
 * is what makes a visitor's upload resumable — an interrupted one continues
 * from the server's offset — instead of the fixed-size chunk protocol, whose
 * chunk indices pinned the size at init and could not adapt mid-flight.
 *
 * The signed-in uploader talks to /files/... and learns its ceilings from the
 * authenticated limits endpoint. A visitor has neither an account nor that
 * endpoint, so the transport below points the same loop at /shares/:token/tus
 * and the public limits endpoint.
 */

import { shareApi, apiError } from './api'
import {
  uploadFileTus,
  MAX_CHUNK_BYTES,
  FALLBACK_CHUNK_BYTES,
  SIMPLE_UPLOAD_LIMIT,
} from './upload'

/**
 * The visitor's tus transport: the signed-in loop pointed at the link-scoped
 * routes. The password rides in the query on every call because the link is the
 * only credential the visitor has.
 */
function shareTusTransport(token, password) {
  return {
    resolveChunkSize: async (explicit) => {
      if (typeof explicit === 'number' && explicit > 0) {
        return Math.min(explicit, MAX_CHUNK_BYTES)
      }
      try {
        const res = await shareApi.uploadLimits(token, password)
        const serverMax = Number(res?.data?.max_chunk_size)
        if (serverMax > 0) return Math.min(serverMax, MAX_CHUNK_BYTES)
      } catch {
        // The link may still upload; fall through to the conservative default.
        // A chunk the server considers too large comes back as a clear 4xx, so
        // the visitor sees a message rather than a silent stall.
      }
      return FALLBACK_CHUNK_BYTES
    },
    // No digest for a visitor's upload. Hashing reads the whole file into
    // memory before the first byte moves, so a large file on a phone sits at
    // 0% with no explanation for as long as the hash takes — the same silent
    // pause that made the resumable path feel stuck. The server only verifies
    // a checksum it is given, exactly as with the share protocol this replaced.
    checksum: async () => '',
    create: (args) => shareApi.tusCreate(token, password, args),
    head: (uploadId) => shareApi.tusHead(token, password, uploadId),
    patch: (uploadId, offset, blob, onProgress, signal) =>
      shareApi.tusPatch(token, password, uploadId, offset, blob, onProgress, signal),
    status: (uploadId) => shareApi.tusStatus(token, password, uploadId),
    remove: (uploadId) => shareApi.tusDelete(token, password, uploadId),
  }
}

/**
 * Upload one file to a write-enabled share.
 *
 * @param {string} token
 * @param {string} password   empty when the link has none
 * @param {File} file
 * @param {object} options
 * @param {string|null} [options.parentId]  shared folder the file belongs to
 * @param {(pct:number)=>void} [options.onProgress]  overall progress 0-100
 * @param {AbortSignal} [options.signal]
 * @returns {Promise<object|null>} the created file record, when the server
 *          returns one (background assembly reports it through status)
 */
export async function uploadToShare(token, password, file, options = {}) {
  const { parentId = null, onProgress, signal } = options

  if (file.size <= SIMPLE_UPLOAD_LIMIT) {
    const form = new FormData()
    form.append('file', file, file.name)
    const res = await shareApi.upload(token, form, password, (pct) => onProgress?.(pct), signal)
    return res.data
  }

  try {
    return await uploadFileTus(file, {
      destination: parentId,
      onProgress: (pct) => onProgress?.(pct),
      signal,
      transport: shareTusTransport(token, password),
      // Namespace the resume key so a visitor and the signed-in owner sharing
      // one browser cannot resume each other's session for the same file.
      fingerprintScope: `share:${token}`,
    })
  } catch (error) {
    // Cancellation is handled by the caller (it flags the row itself); wrapping
    // it would replace the abort with a generic message.
    if (signal?.aborted) throw error
    throw new Error(apiError(error, `Failed to upload ${file.name}`))
  }
}
