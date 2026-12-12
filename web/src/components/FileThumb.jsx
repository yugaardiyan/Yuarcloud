import React, { useEffect, useState } from 'react'
import { ImageOff } from 'lucide-react'
import { FileIcon } from './FileIcon'
import { useInView } from '../hooks/useInView'
import { ensurePreviewToken } from '../utils/previewToken'
import { fileApi } from '../utils/api'

/** The width the server downscales a listing thumbnail to. */
const THUMB_WIDTH = 64

/**
 * Whether a listing should draw the file itself rather than its type glyph.
 *
 * Only a declared image/* or video/* qualifies. The preview route answers with
 * the stored content type and `X-Content-Type-Options: nosniff`, so a file that
 * arrived as application/octet-stream would render as a broken frame instead of
 * a picture; those keep the glyph, which is how `iconClassFor` treats them too.
 */
function thumbKindOf(item) {
  if (!item || item.is_dir) return null
  const mime = item.mime_type || ''
  if (mime.startsWith('image/')) return 'image'
  if (mime.startsWith('video/')) return 'video'
  return null
}

// The signed-in source: a media URL needs a short-lived, per-file token that
// the session token is exchanged for first.
async function signedInSrcFor(item, width) {
  const token = await ensurePreviewToken(item.id)
  return token ? fileApi.previewUrl(item, token, width) : null
}

/**
 * A file's icon slot: the image or a video frame when it has one, the type
 * glyph otherwise.
 *
 * The glyph stays up until the media has actually painted, so a slow token
 * exchange or download never leaves an empty box where the icon was. The
 * per-file work is deferred until the slot scrolls near the viewport, which is
 * what keeps a folder of thousands of photos from minting a token for each one
 * the moment the list renders.
 *
 * `srcFor` lets the public share page point at its token-free URLs instead of
 * the signed-in ones; it receives `(item, width)` and may return a string or a
 * promise of one.
 */
export default function FileThumb({ item, srcFor = signedInSrcFor, width = THUMB_WIDTH }) {
  const kind = thumbKindOf(item)
  // A row the server flagged as gone. There is nothing to fetch, so the slot
  // draws the media-missing glyph instead of trying and failing.
  const missing = Boolean(kind && item.missing)
  const [ref, inView] = useInView()
  const [src, setSrc] = useState(null)
  const [failed, setFailed] = useState(false)
  const [loaded, setLoaded] = useState(false)

  useEffect(() => {
    if (!kind || missing || !inView) return undefined
    let cancelled = false
    setFailed(false)
    setLoaded(false)
    let result
    try {
      result = srcFor(item, width)
    } catch {
      setFailed(true)
      return undefined
    }
    Promise.resolve(result).then(
      (url) => { if (!cancelled) setSrc(url) },
      () => { if (!cancelled) setFailed(true) },
    )
    return () => { cancelled = true }
    // srcFor is deliberately not a dependency: it is a stable builder, and the
    // item identity and width are what change the result.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [item?.id, kind, missing, inView, width])

  if (missing) {
    return (
      <span className="file-thumb" data-missing="true" ref={ref}>
        <ImageOff className="file-thumb-missing" aria-hidden="true" />
      </span>
    )
  }

  const showMedia = Boolean(kind && src && !failed)

  return (
    <span className="file-thumb" ref={ref}>
      {/* The glyph keeps the slot until the media is actually on screen. An
          image clears it on load, because a decoded image has painted. A video
          can fire loadeddata with a frame the browser never draws, leaving an
          empty tile, so its glyph stays underneath and only gets covered once
          a frame really renders. */}
      {(!(showMedia && loaded) || kind === 'video') && <FileIcon item={item} />}
      {showMedia && (
        kind === 'video' ? (
          <video
            className="file-thumb-media"
            src={`${src}#t=0.1`}
            preload="metadata"
            muted
            playsInline
            style={{ opacity: loaded ? 1 : 0 }}
            onLoadedData={() => setLoaded(true)}
            onError={() => setFailed(true)}
          />
        ) : (
          <img
            className="file-thumb-media"
            src={src}
            alt=""
            loading="lazy"
            decoding="async"
            style={{ opacity: loaded ? 1 : 0 }}
            onLoad={() => setLoaded(true)}
            onError={() => setFailed(true)}
          />
        )
      )}
    </span>
  )
}
