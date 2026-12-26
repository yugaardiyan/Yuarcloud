import { fileApi } from './api'
import { ensurePreviewToken } from './previewToken'

// The sharp width the image viewer asks for. Kept next to the warm-up so the
// preloaded URL is byte-for-byte the same as the one PreviewModal will request.
export const PREVIEW_WIDTH = (() => {
  if (typeof window === 'undefined') return 2048
  const dpr = window.devicePixelRatio || 1
  const pixels = Math.ceil((window.innerWidth || 1024) * dpr)
  return Math.min(2048, Math.max(1024, pixels))
})()

const pending = new Map()
let hoverTimer = null

export function cancelImagePreviewWarm() {
  if (!hoverTimer) return
  clearTimeout(hoverTimer)
  hoverTimer = null
}

/**
 * Wait a beat after the pointer lands on an image before warming it, so
 * sweeping the cursor across a grid does not fetch every row it crosses.
 */
export function scheduleImagePreviewWarm(item) {
  cancelImagePreviewWarm()
  if (!item || item.is_dir || !String(item.mime_type || '').startsWith('image/')) return
  hoverTimer = setTimeout(() => {
    hoverTimer = null
    warmImagePreview(item)
  }, 70)
}

/**
 * Start fetching the full-size preview as soon as the pointer shows intent to
 * open an image. The placeholder is already instant; this also lets the sharp
 * copy render into the browser cache before the click finishes, which matters
 * most for the first open of a photo whose server preview is not cached yet.
 */
export function warmImagePreview(item) {
  cancelImagePreviewWarm()
  if (!item || item.is_dir || !String(item.mime_type || '').startsWith('image/')) return
  ensurePreviewToken(item.id).then((token) => {
    if (!token) return
    const url = fileApi.previewUrl(item, token, PREVIEW_WIDTH)
    if (pending.has(url)) return
    const img = new Image()
    pending.set(url, img)
    const release = () => {
      if (pending.get(url) === img) pending.delete(url)
    }
    img.onerror = release
    img.decoding = 'async'
    img.src = url
    if (typeof img.decode === 'function') {
      img.decode().catch(() => {}).finally(release)
    } else {
      img.onload = release
    }
  }).catch(() => {})
}

/**
 * Warm the images beside the open one so paging does not wait on a placeholder;
 * videos and missing items are skipped by warmImagePreview.
 */
export function warmAdjacentImages(item, items) {
  if (!item?.id || !items || items.length < 2) return
  const at = items.findIndex((f) => f.id === item.id)
  if (at < 0) return
  warmImagePreview(items[at + 1])
  warmImagePreview(items[at - 1])
}
